import { boundBlockNesting, maxBlockNesting } from "@legion/proof-editor/block-nesting";
import { armListTabExit, armsListTabExit, isListTabExit } from "@legion/proof-editor/list-tab-exit";
import { decodeNamedCharacterReference } from "decode-named-character-reference";
import { fromMarkdown, type Options, type Transform } from "mdast-util-from-markdown";
import { gfmAutolinkLiteralFromMarkdown } from "mdast-util-gfm-autolink-literal";
import { gfmStrikethroughFromMarkdown } from "mdast-util-gfm-strikethrough";
import { gfmAutolinkLiteral } from "micromark-extension-gfm-autolink-literal";
import { gfmStrikethrough } from "micromark-extension-gfm-strikethrough";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { moveTheBox } from "../doc/readers-place";
import { diffRange } from "./block-spans";

boundBlockNesting();

type Block = Parameters<Transform>[0]["children"][number];
type Item = Extract<Block, { type: "listItem" }>;

type List = Extract<Block, { type: "list" }>;

/** A node of a paragraph's words: text, or a mark, picture, tag or line break around or among
 *  them. */
type Inline = Extract<Block, { type: "paragraph" }>["children"][number];

/** CommonMark with GFM's strikethrough and bare web addresses, so that the list keys read the
 *  marks and the units of an item's words as the Proof editor holds them (`splitMarks`,
 *  `unitAround`). A task's box stays words, as the list keys read it, and no other GFM construct
 *  changes which lines are list items. The bare addresses' transform, which finds a few more of
 *  them in the text after the parse, is left out: it leaves the links it makes, and the text
 *  around them, with no place in the source. */
const ITEM_WORDS: Options = {
  extensions: [gfmStrikethrough(), gfmAutolinkLiteral()],
  mdastExtensions: [
    gfmStrikethroughFromMarkdown(),
    { ...gfmAutolinkLiteralFromMarkdown(), transforms: [] },
  ],
};

interface Located {
  readonly item: Item;
  readonly previous: Item | undefined;
  readonly parent: Item | undefined;
  readonly list: List;
  /** The block right before `list` in the blocks that hold it. */
  readonly before: Block | undefined;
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

function columns(text: string, column = 0): number {
  for (const character of text) column += character === "\t" ? 4 - (column % 4) : 1;
  return column;
}

function quotePrefixLength(line: string, count: number): number {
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

function indentation(line: string, quotes: number) {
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

function markerWidth(token: string, padding: string, column: number): number {
  const after = column + token.length;
  const width = columns(padding, after) - after;
  // CommonMark treats more than four padding columns as one, followed by code indentation.
  return token.length + (width >= 1 && width <= 4 ? width : 1);
}

interface ListMarker {
  readonly at: number;
  readonly baseColumn: number;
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

function markerLine(
  text: string,
  start: number,
  quotes = Number.POSITIVE_INFINITY
): ListMarker | undefined {
  const newline = text.indexOf("\n", start);
  let end = newline === -1 ? text.length : newline;
  if (text[end - 1] === "\r") end--;
  const line = text.slice(start, end);
  const indent = indentation(line, quotes);
  const match = /^([-+*]|\d{1,9}[.)])([ \t]*)(.*)$/.exec(line.slice(indent.indentEnd));
  if (match === null || (match[2] === "" && match[3] !== "")) return undefined;
  return {
    ...indent,
    at: start + indent.indentEnd,
    empty: /^(?:\[[ xX]\][ \t]*)?$/.test(match[3]),
    end,
    padding: match[2],
    token: match[1],
    width: markerWidth(match[1], match[2], indent.baseColumn + indent.indent),
  };
}

/** Where the line that holds `offset` starts. Offset 0 takes a case of its own: `lastIndexOf`
 *  reads a negative start as 0, so it would find a line break that opens `text`. */
function lineStart(text: string, offset: number): number {
  return offset === 0 ? 0 : text.lastIndexOf("\n", offset - 1) + 1;
}

/** Reads an offset of the source as the same offset of `text`, when the two are one string. */
const sameOffset = (offset: number) => offset;

/** `original` reads an offset of the source `locate` parsed as an offset of `text`. */
function marker(text: string, item: Item, quotes: number, original = sameOffset) {
  const point = item.position?.start;
  if (point?.offset === undefined) return undefined;
  const offset = original(point.offset);
  const start = lineStart(text, offset);
  const result = markerLine(text, start, quotes);
  return result?.at === offset ? result : undefined;
}

/** Reads this node's marker even when outer list markers precede it on the same line.
 *  Those markers become continuation spaces, leaving the quotes and their content indentation.
 *  A lift separates the line at `split`; its other lines still move by their content columns. */
function selectionMarker(
  text: string,
  item: Item,
  quotes: number,
  original = sameOffset
): ListMarker | undefined {
  const ownLine = marker(text, item, quotes, original);
  if (ownLine !== undefined) return ownLine;
  const point = item.position?.start.offset;
  if (point === undefined) return undefined;
  const offset = original(point);
  const head = markerLine(text, offset, 0);
  if (head === undefined || head.at !== offset) return undefined;
  const start = lineStart(text, offset);
  const line = text.slice(start, offset);
  const containers = line.replace(/[^ \t>]/g, " ");
  let prefixEnd = quotePrefixLength(containers, quotes);
  // A normalized marker is not the quote's optional following space.
  if (containers[prefixEnd - 1] !== line[prefixEnd - 1]) prefixEnd--;
  const baseColumn = columns(containers.slice(0, prefixEnd));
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

interface SourceEdit {
  readonly start: number;
  readonly end: number;
  readonly text: string;
}

/** A list key's edit of a box's text: `replacement` for `start`..`end`, and where an offset of the
 *  old text stands in the new one. */
interface ListTabEdit {
  readonly start: number;
  readonly end: number;
  readonly replacement: string;
  readonly map: (position: number) => number;
}

/** Whether `edit` leaves the text as it was: it puts nothing in place of nothing. */
function changesNothing(edit: ListTabEdit): boolean {
  return edit.start === edit.end && edit.replacement === "";
}

/** Content put after a bare marker, at `at`, so that CommonMark shows the marker's list context. */
interface Probe {
  readonly at: number;
  readonly text: string;
}

/** `text` with each probe, in order of `at`, put in, and how an offset of that source maps back
 *  onto `text`: an offset inside a probe reads as the place the probe was put. */
function withProbes(text: string, probes: readonly Probe[]) {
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
function probeAfter(candidate: ListMarker): Probe {
  return { at: candidate.end, text: candidate.padding === "" ? " x" : "x" };
}

/** A bare nested marker can be a lazy paragraph continuation, and one with no space after it a
 *  setext underline. With content after it, the marker `candidate` reads on `line` is the item
 *  it is being typed as, kept only where that item is nested in another item. */
function probeLine(text: string, line: number, candidate: ListMarker) {
  const { original, source } = withProbes(text, [probeAfter(candidate)]);
  const found = locate(fromMarkdown(source).children, line);
  return found?.parent === undefined ? undefined : { found, original };
}

/** A list item a key finds on its own line, and how an offset of the source it was read from
 *  maps onto the box's text. */
interface LineItem {
  readonly found: Located;
  readonly original: (offset: number) => number;
}

/** The list item whose own line starts at `start`, where `candidate` reads that line's marker.
 *  `tree` is `text`'s own, read with `ITEM_WORDS`, where the caller has already parsed it. */
function locateLine(
  text: string,
  start: number,
  candidate: ListMarker,
  tree: readonly Block[] = fromMarkdown(text, ITEM_WORDS).children
): LineItem | undefined {
  const line = text.slice(0, start).split("\n").length;
  const found = locate(tree, line);
  if (found !== undefined) return { found, original: sameOffset };
  // Probe a bare marker's list context with content, but build the edit only from the original,
  // still-empty source.
  return candidate.empty ? probeLine(text, line, candidate) : undefined;
}

/** Moves each line with words of `text` from `start` to `end`, inside `quotes` quotes, by `shift`
 *  columns, and left by up to `excess` more, as far as `column` and no further, adding the changes
 *  to `edits`. */
function shiftLines(
  text: string,
  start: number,
  end: number,
  shift: number,
  quotes: number,
  edits: SourceEdit[],
  excess = 0,
  column = 0
): void {
  if (shift === 0 && excess === 0) return;
  let lineStart = start;
  for (const source of text.slice(start, end).split("\n")) {
    const at = lineStart;
    lineStart += source.length + 1;
    const indent = indentation(source, quotes);
    // A CR can end a source line; Unicode spaces on that line are content, not Markdown blanks.
    if (/^[ \t]*\r?$/.test(source.slice(indent.indentEnd))) continue;
    const left = Math.min(excess, Math.max(0, indent.indent - column));
    const width = Math.max(0, indent.indent + shift - left);
    const extra = indent.needsQuoteSpace && width > 0 ? 1 : 0;
    const spaces = " ".repeat(width + extra);
    if (source.slice(indent.prefixEnd, indent.indentEnd) !== spaces) {
      edits.push({ end: at + indent.indentEnd, start: at + indent.prefixEnd, text: spaces });
    }
  }
}

/** Re-indents the source lines of `item`, whose marker `head` reads: its marker line by `by`, with
 *  `token` as its marker, and each later line with words by as far as the item's content moves.
 *  Adds the changes to `edits` and returns the column the item's content then starts at and
 *  where the item ends. `original` maps an offset of the source `item` was parsed from onto
 *  `text`. */
function moveItem(
  text: string,
  item: Item,
  head: ListMarker,
  by: number,
  token: string,
  quotes: number,
  original: (offset: number) => number,
  edits: SourceEdit[]
): { readonly column: number; readonly end: number } | undefined {
  const itemEnd = item.position?.end.offset;
  if (itemEnd === undefined) return undefined;
  const end = original(itemEnd);
  const nextIndent = head.indent + by;
  const nextBase = head.baseColumn + (head.needsQuoteSpace && nextIndent > 0 ? 1 : 0);
  const nextWidth = markerWidth(token, head.padding, nextBase + nextIndent);
  if (head.split !== undefined) {
    edits.push({
      end: head.at,
      start: head.split.start,
      text: `\n${head.split.prefix}${" ".repeat(nextIndent)}`,
    });
  } else {
    shiftLines(text, head.at - head.indentEnd, head.end, by, quotes, edits);
  }
  if (token !== head.token) {
    edits.push({ end: head.at + head.token.length, start: head.at, text: token });
  }
  const continuationShift = nextIndent + nextWidth - head.indent - head.width;
  shiftLines(text, head.end, end, continuationShift, quotes, edits);
  return { column: nextBase + nextIndent + nextWidth, end };
}

/** Whether a numbered item marked `token` that Tab puts in `other`'s sublist joins the numbered
 *  list `other` ends with. Where it does not, it opens a list, which can interrupt `other`'s
 *  paragraph only when it starts at 1. */
function joinsList(
  text: string,
  other: Item,
  token: string,
  quotes: number,
  original: (offset: number) => number,
  readMarker = marker
): boolean {
  const nested = other.children.at(-1);
  const first = nested?.type === "list" ? nested.children[0] : undefined;
  return (
    nested?.type === "list" &&
    nested.ordered === true &&
    first !== undefined &&
    readMarker(text, first, quotes, original)?.token.at(-1) === token.at(-1)
  );
}

/** Where the paragraph `item` ends with ends in `text`; undefined where the item ends with another
 *  block, or with a paragraph that holds no more than a probe. */
function endingParagraph(item: Item, original: (offset: number) => number): number | undefined {
  const last = item.children.at(-1);
  const start = last?.type === "paragraph" ? last.position?.start.offset : undefined;
  const end = last?.position?.end.offset;
  if (start === undefined || end === undefined) return undefined;
  return original(start) < original(end) ? original(end) : undefined;
}

/** Where, in `text`, the paragraph ends that the list of an item opens right after: where the item
 *  is its list's first, with no item `previous` to it, and `before`, the block before its list, is
 *  a paragraph; undefined anywhere else. `original` maps an offset of the source the blocks were
 *  parsed from onto `text`. */
function paragraphBeforeList(
  previous: Item | undefined,
  before: Block | undefined,
  original: (offset: number) => number
): number | undefined {
  const end =
    previous === undefined && before?.type === "paragraph"
      ? before.position?.end.offset
      : undefined;
  return end === undefined ? undefined : original(end);
}

/** Where, in `text`, the paragraph ends that the line of the item `found` opens right after: the
 *  one the list of the line's first item opens right after (`paragraphBeforeList`). That item is
 *  `found` itself or, where `found`'s marker follows others on the line (`caretItem`), the item
 *  whose marker opens the line: each item whose marker follows on the line is its list's first,
 *  and that list its parent's first block, so no paragraph comes between them. */
function lineParagraph(found: Located, original: (offset: number) => number): number | undefined {
  const first = found.lineFirst ?? found;
  return paragraphBeforeList(first.previous, first.before, original);
}

/** Whether the line of the marker `head` opens right after a paragraph that ends at
 *  `paragraphEnd`. */
function followsParagraph(text: string, head: ListMarker, paragraphEnd: number | undefined) {
  return (
    paragraphEnd !== undefined && text.indexOf("\n", paragraphEnd) + 1 === head.at - head.indentEnd
  );
}

/** Whether the item whose marker is `head` has nothing after its marker and stands on the line
 *  right after a paragraph that ends at `paragraphEnd` (`followsParagraph`). Such an item cannot
 *  interrupt the paragraph: CommonMark reads it as more of the paragraph's words, or under `-` as
 *  a setext underline. A task's box alone is words to CommonMark, so its item can interrupt it. */
function continuesParagraph(
  text: string,
  head: ListMarker,
  paragraphEnd: number | undefined
): boolean {
  return (
    followsParagraph(text, head, paragraphEnd) &&
    head.at + head.token.length + head.padding.length === head.end
  );
}

/** Whether the line of the item whose marker is `head`, right after a paragraph that ends at
 *  `paragraphEnd`, holds a marker that cannot interrupt that paragraph: `head` with nothing after
 *  it (`continuesParagraph`), or a marker after it on the line, after any that can, that cannot
 *  (`interruptsParagraph`), with words after it or none. CommonMark reads each marker before it as
 *  an item, each in the one before, and it, with what follows it, as the words of the last of
 *  them: `Para\n- - ` as a list whose item holds `-`, and `Para\n- 2. x` as one whose item holds
 *  `2. x`. */
function lineContinuesParagraph(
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

/** A blank line inside the quotes of the line that starts at `start`, whose marker `head` reads:
 *  the line's quotes, with no blank after the last, and a line break. */
function quotedBlankLine(text: string, start: number, head: ListMarker): string {
  return `${text.slice(start, start + head.prefixEnd).replace(/[ \t]+$/, "")}\n`;
}

/** Shift+Tab on the items of `list` at the indexes `lifted`, in order: each moves out to the
 *  marker column of `parent`, the item the list stands in, and the items after it, up to the
 *  next one lifted, move with their subtrees to its content column, so they stay at their level
 *  as its children. Where the first of those items holds a marker that cannot interrupt a
 *  paragraph, its own with nothing after it or one after it on its line
 *  (`lineContinuesParagraph`), and its line follows the paragraph the lifted item ends with, a
 *  blank line goes before it, so CommonMark keeps it as an item and its sublist as a list. Where
 *  the first lifted item's marker follows `parent`'s on their line, as Bravo's in `- - Bravo`, the
 *  lift leaves that line with `parent`'s marker last, after the markers before it, if any, and
 *  with nothing after it; where that line opens right after a paragraph, which ends at
 *  `parentParagraph` (`lineParagraph`), a blank line goes before it too. The blocks `after`,
 *  which follow the list in `parent`'s item, move by as far as the last lifted item's content
 *  column stands from `parent`'s (`contentIndent`), so they stay in the lifted item, where the
 *  Proof editor puts them. Where that item ends the list and holds nothing beyond its marker
 *  line, its marker on a line of its own or after `parent`'s, a blank line after it would end
 *  it, empty, and leave the blocks out of the list: the blank lines between its marker line and
 *  the blocks go, so they stay in it. Where `apart`, as for the newline key on that item
 *  (`emptyItemEdit`), the blocks go in an item of their own right after it, as the Proof
 *  editor's Enter lifts the item and puts its parent's later blocks in a new item that copies
 *  `parent`: its marker is the next of the lifted item's list where that item goes on `parent`'s
 *  list (`sameList`), else the next of `parent`'s (`nextMarker`), and a paragraph there takes
 *  `parent`'s task box, as GFM reads one (`afterTaskBox`). That marker takes the first block's
 *  indent up to `parent`'s content column. Indented code keeps its blanks past that column after
 *  the marker; any other block but a paragraph moves left by them instead, its later lines as far
 *  as that column, so the marker keeps its own padding and the blocks after it stay in the new
 *  item, and a fence's code keeps its own. Past item 999999999, which no marker follows,
 *  no new item goes there, and the blocks stay in the lifted item, as Shift+Tab keeps them: the
 *  key still moves the item out. Where the lifted item goes on `parent`'s list, on a line of its
 *  own, the blank lines before it go too, so no blank line separates it from the item before it.
 *  Adds the changes to `edits` and returns where the last line it moves ends. */
function liftItems(
  text: string,
  list: List,
  lifted: readonly number[],
  parent: ListMarker,
  parentParagraph: number | undefined,
  after: readonly Block[],
  quotes: number,
  original: (offset: number) => number,
  edits: SourceEdit[],
  readMarker = marker,
  apart = false
): number | undefined {
  let column = 0;
  let last = -1;
  let next = 0;
  let end: number | undefined;
  // The last lifted item and its token, where it ends the list, holds nothing beyond its marker
  // line and has blocks after it.
  let empty: { readonly head: ListMarker; readonly token: string } | undefined;
  for (let index = lifted[0]; index < list.children.length; index++) {
    const item = list.children[index];
    const head = readMarker(text, item, quotes, original);
    if (head === undefined) return undefined;
    const lifts = index === lifted[next];
    // Proof's lift wraps the remaining siblings in a new sublist under the lifted item.
    // Count that list from 1 so CommonMark does not read it as a lazy continuation.
    const token = last === -1 || !list.ordered ? head.token : `${index - last}${head.token.at(-1)}`;
    const indent = lifts
      ? parent.indent
      : column - head.baseColumn - (head.needsQuoteSpace ? 1 : 0);
    if (lifts && index === list.children.length - 1 && after.length > 0 && head.empty) {
      const itemEnd = item.position?.end.offset;
      if (itemEnd !== undefined && original(itemEnd) <= head.end) empty = { head, token };
    }
    if (empty !== undefined && apart && head.split === undefined && sameList(parent.token, token)) {
      // The blank lines between the line before and the lifted item's line go.
      const markerLineStart = head.at - head.indentEnd;
      let blankStart = markerLineStart;
      while (blankStart > 0 && !holdsWords(text, lineStart(text, blankStart - 1), quotes)) {
        blankStart = lineStart(text, blankStart - 1);
      }
      if (blankStart > 0 && blankStart < markerLineStart) {
        edits.push({ end: markerLineStart - 1, start: blankStart - 1, text: "" });
      }
    }
    // An item the lift leaves with a marker on its line that cannot interrupt the paragraph that
    // line comes right after gets a blank line before that line, as the document editor writes
    // it: the first adopted item, after the lifted item's last paragraph, and `parent`, whose line
    // the split from the lifted item's marker (`selectionMarker`) cuts back to its own marker,
    // which then has nothing after it, after the paragraph that line opens right after. An
    // existing blank line or another last block already keeps them apart.
    const emptied = lifts
      ? head.split !== undefined && followsParagraph(text, parent, parentParagraph)
      : index === last + 1 &&
        lineContinuesParagraph(text, head, endingParagraph(list.children[last], original));
    if (emptied) {
      // A lifted item that shares `parent`'s line starts on that line too.
      const markerLineStart = head.at - head.indentEnd;
      edits.push({
        end: markerLineStart,
        start: markerLineStart,
        text: quotedBlankLine(text, markerLineStart, head),
      });
    }
    const moved = moveItem(text, item, head, indent - head.indent, token, quotes, original, edits);
    if (moved === undefined) return undefined;
    if (lifts) {
      column = moved.column;
      last = index;
      next++;
    }
    end = moved.end;
  }
  const first = after[0]?.position?.start.offset;
  const lastBlock = after.at(-1)?.position?.end.offset;
  if (end === undefined || first === undefined || lastBlock === undefined) return end;
  const blocksStart = lineStart(text, original(first));
  const blocksEnd = original(lastBlock);
  let shift = column - (parent.baseColumn + contentIndent(parent));
  let shiftFrom = blocksStart;
  if (empty !== undefined) {
    // The blank lines after the empty item's marker line go.
    edits.push({ end: blocksStart - 1, start: text.indexOf("\n", empty.head.end), text: "" });
    const before = sameList(parent.token, empty.token) ? empty.token : parent.token;
    const token = apart ? nextMarker(before) : undefined;
    if (token !== undefined) {
      const parentWords = parent.at + parent.token.length + parent.padding.length;
      const paragraph = after[0].type === "paragraph";
      // A paragraph in the new item, which copies `parent`, takes `parent`'s task box.
      const box =
        paragraph && afterTaskBox(text, parentWords) !== parentWords
          ? `${text.slice(parentWords, parentWords + 3)} `
          : "";
      const lineEnd = text.indexOf("\n", blocksStart);
      const line = text.slice(blocksStart, lineEnd === -1 ? text.length : lineEnd);
      const blocksIndent = indentation(line, quotes);
      // Indented code keeps its blanks past `parent`'s content column after the marker. Any other
      // block but a paragraph moves left by them, its later lines as far as that column, so the
      // marker keeps its own padding, the blocks after it stay in the new item, and a fence's code
      // keeps its own (`shiftLines`).
      const past = paragraph ? 0 : Math.max(0, blocksIndent.indent - contentIndent(parent));
      const excess = past < 4 ? past : 0;
      // The first block's line takes the new item's marker in place of its indent, and the
      // blocks move to that item's content column.
      const quoteSpace = blocksIndent.needsQuoteSpace ? " " : "";
      edits.push({
        end: blocksStart + blocksIndent.indentEnd,
        start: blocksStart + blocksIndent.prefixEnd,
        text: `${quoteSpace}${" ".repeat(parent.indent)}${token} ${box}${" ".repeat(past - excess)}`,
      });
      // A thematic break written with the new marker's own character would join the marker as
      // one longer break, ending the list: it is written with underscores instead, which no
      // marker uses, so it stays a break in the new item.
      const breakStart = blocksStart + blocksIndent.indentEnd;
      if (after[0].type === "thematicBreak" && text[breakStart] === token) {
        edits.push({ end: lineEnd === -1 ? text.length : lineEnd, start: breakStart, text: "___" });
      }
      shift = parent.indent + token.length + 1 - contentIndent(parent);
      shiftFrom = lineEnd + 1;
      if (excess > 0 && shiftFrom > 0) {
        const blockEnd = original(after[0].position?.end.offset ?? lastBlock);
        shiftLines(text, shiftFrom, blockEnd, shift, quotes, edits, excess, contentIndent(parent));
        shiftFrom = blockEnd;
      }
    }
  }
  if (shift !== 0 && shiftFrom > 0) shiftLines(text, shiftFrom, blocksEnd, shift, quotes, edits);
  return empty === undefined && shift === 0 ? end : blocksEnd;
}

/** The marker of the item after one marked `token` in its list: the same bullet, or the next
 *  number with the same delimiter; undefined after 999999999, the largest number CommonMark
 *  reads, where a ten-digit number would be no marker. */
function nextMarker(token: string): string | undefined {
  if (!/^\d/.test(token)) return token;
  const next = Number(token.slice(0, -1)) + 1;
  return next > 999_999_999 ? undefined : `${next}${token.at(-1)}`;
}

/** Whether an item marked `token` goes on the list of an item marked `other` where it follows it:
 *  the same bullet, or a number with the same delimiter. */
function sameList(other: string, token: string): boolean {
  return /^\d/.test(token) ? /^\d/.test(other) && other.at(-1) === token.at(-1) : other === token;
}

/** The edit that makes `edits`, in order of `start` and apart, to `text` from `start` to `end`. */
function joinEdits(
  text: string,
  start: number,
  end: number,
  edits: readonly SourceEdit[]
): ListTabEdit {
  const pieces: string[] = [];
  let copied = start;
  for (const edit of edits) {
    pieces.push(text.slice(copied, edit.start), edit.text);
    copied = edit.end;
  }
  pieces.push(text.slice(copied, end));
  const replacement = pieces.join("");
  const map = (position: number) => {
    let shift = 0;
    for (const edit of edits) {
      if (position < edit.start) break;
      if (position <= edit.end) {
        const offset =
          position === edit.end
            ? edit.text.length
            : Math.min(position - edit.start, edit.text.length);
        return edit.start + shift + offset;
      }
      shift += edit.text.length - (edit.end - edit.start);
    }
    return position + shift;
  };
  return { end, map, replacement, start };
}

/** Moves the item whose words the caret stands in, an inner item where markers share its line
 *  (`caretItem`), with its source subtree, and on lift adopts its later siblings at their old
 *  depth and the blocks after its list in its parent item. A caret before the item's words on its
 *  marker line stands in that item, and `map` puts it where the Proof editor's caret stands, which
 *  has no place before the words: at their start (`itemPlace`), past the opening delimiters of the
 *  marks they open with (`afterOpeners`), whether the key moves the item or is taken with no
 *  change. Any other caret `map` keeps where the person put it, moved only with the text the key
 *  changes. `tree` is `text`'s own, read with `ITEM_WORDS`, where the caller has already parsed
 *  it. */
export function listTabEdit(
  text: string,
  caret: number,
  outdent: boolean,
  tree?: readonly Block[]
): ListTabEdit | undefined {
  const start = lineStart(text, caret);
  const candidate = markerLine(text, start);
  if (candidate === undefined) return undefined;
  const item = caretLineItem(text, start, caret, candidate, tree);
  if (item === undefined) return undefined;
  const edit = itemTabEdit(text, start, item, outdent);
  if (edit === undefined) return undefined;
  const words = itemPlace(text, item.head, caret);
  if (words === caret) return edit;
  const place = afterOpeners(text, item.nodes, words);
  return { ...edit, map: (position) => edit.map(position === caret ? place : position) };
}

/** The edit Tab, or Shift+Tab where `outdent`, makes for the item `found` whose own line starts at
 *  `start`. The item, and the item it moves by, can be one whose marker follows another's on its
 *  line (`selectionMarker`); Shift+Tab on such an item reads the paragraph, if any, that its line
 *  opens right after (`lineParagraph`, `liftItems`). Where `apart`, as for the newline key on an
 *  empty last item (`emptyItemEdit`), Shift+Tab puts the parent's blocks after the item's list in
 *  an item of their own after it (`liftItems`). */
function itemTabEdit(
  text: string,
  start: number,
  { found, original }: LineItem,
  outdent: boolean,
  apart = false
): ListTabEdit | undefined {
  const quotes = found.quotes;
  const current = selectionMarker(text, found.item, quotes);
  if (current === undefined) return undefined;
  const unchanged = { end: start, map: (position: number) => position, replacement: "", start };
  const otherItem = outdent ? found.parent : found.previous;
  if (otherItem === undefined) return unchanged;
  const other = selectionMarker(text, otherItem, quotes);
  if (other === undefined) return unchanged;
  const by = outdent ? other.indent - current.indent : other.indent + other.width - current.indent;
  if (by === 0) return unchanged;

  const edits: SourceEdit[] = [];
  if (outdent) {
    const index = found.list.children.indexOf(found.item);
    const blocks = otherItem.children;
    const after = blocks.slice(blocks.indexOf(found.list) + 1);
    const end = liftItems(
      text,
      found.list,
      [index],
      other,
      lineParagraph(found, original),
      after,
      quotes,
      original,
      edits,
      selectionMarker,
      apart
    );
    // Blank lines the lift takes out before the item's line start the edit there.
    if (end === undefined) return undefined;
    return joinEdits(text, Math.min(start, edits[0].start), end, edits);
  }
  if (!fits(found.item, found.depth + 2)) return unchanged;
  const token =
    found.list.ordered &&
    !joinsList(text, otherItem, current.token, quotes, original, selectionMarker)
      ? `1${current.token.at(-1)}`
      : current.token;
  const moved = moveItem(text, found.item, current, by, token, quotes, original, edits);
  return moved === undefined ? undefined : joinEdits(text, start, moved.end, edits);
}

/** CommonMark without GFM reads a task's box as words. GFM's words start after the box and its
 *  following space or tab, or on the next line when the box ends its own line. */
function afterTaskBox(text: string, words: number): number {
  const box = /\[[ xX]\](?:[ \t]*\r?\n[ \t>]*|[ \t])/y;
  box.lastIndex = words;
  return box.test(text) ? box.lastIndex : words;
}

/** Where `offset`, on the marker line whose marker `head` reads, stands in the Proof editor: an
 *  offset before the item's words stands at their start, since the editor has no place in the
 *  indent, quote prefix, marker, padding or task box before them. An empty item has one place,
 *  after its marker and box. An offset in or after the words stays where it is. */
function itemPlace(text: string, head: ListMarker, offset: number): number {
  let item = head;
  let words = item.at + item.token.length + item.padding.length;
  // An offset past an item's place, inside the marker of an item on the same line, stands at that
  // inner item's words.
  while (!item.empty && offset > words) {
    const inner = markerLine(text, words, 0);
    if (inner?.at !== words) break;
    item = inner;
    words = item.at + item.token.length + item.padding.length;
  }
  if (item.empty) return Math.max(offset, item.end);
  return Math.max(offset, afterTaskBox(text, words));
}

/** Maps a selection end before an item's words on its marker line to their start (`itemPlace`).
 *  `items` holds the lines an item starts on (`itemLines`), so an end on a line that only looks
 *  like a marker, such as more of a paragraph, stays where it is. */
function toItemWords(text: string, offset: number, items: ReadonlyMap<number, boolean>): number {
  const start = lineStart(text, offset);
  const head = markerLine(text, start);
  if (head === undefined || !items.has(text.slice(0, start).split("\n").length)) return offset;
  return itemPlace(text, head, offset);
}

/** Whether the selection, after its ends map to item words, holds part of the words of one of
 *  the item's own paragraphs, not of its nested lists, as the Proof editor's `touchesParagraph`
 *  reads it. A task's words start after its box. An item that opens with no words has one place,
 *  after its marker and box: the selection touches it when it reaches that place, including
 *  when its original end stood at the item's line start. */
function touchesItem(
  text: string,
  item: Item,
  head: ListMarker | undefined,
  original: (offset: number) => number,
  from: number,
  to: number
): boolean {
  if (head === undefined) return false;
  const first = item.children[0];
  const firstEnd = first?.type === "paragraph" ? first.position?.end.offset : undefined;
  // A task's box alone, and the content a probe put after a bare marker, are no words.
  const opensWithWords = firstEnd !== undefined && !(head.empty && original(firstEnd) <= head.end);
  if (!opensWithWords) {
    const end = head.empty ? head.end : head.at + head.token.length + head.padding.length;
    if (from <= end && end <= to) return true;
  }
  return item.children.some((child, index) => {
    if (child.type !== "paragraph" || (index === 0 && !opensWithWords)) return false;
    const childStart = child.position?.start.offset;
    const childEnd = child.position?.end.offset;
    if (childStart === undefined || childEnd === undefined || from >= original(childEnd)) {
      return false;
    }
    const words = index === 0 ? afterTaskBox(text, original(childStart)) : original(childStart);
    return words < to;
  });
}

/** For each line an item starts on, whether the first item there in document order, the one
 *  `locate` finds, stands in another item. */
function itemLines(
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

/** The tree the moves of the selection `from`..`to` are planned in, how an offset of the source it
 *  was parsed from maps onto `text`, and the lines of `bare` markers. A bare marker on a line of
 *  the selection that is no item is probed as `locateLine` probes it, and kept where the probe
 *  makes it an item in another item. One parse with every probe reads them all; where it keeps
 *  only some, a last parse holds those alone. `tree` is `text`'s own, with no probe. */
function selectionTree(text: string, from: number, to: number, tree: readonly Block[]) {
  const candidates: { readonly line: number; readonly probe: Probe }[] = [];
  let items: Map<number, boolean> | undefined;
  let start = lineStart(text, from);
  for (let line = text.slice(0, start).split("\n").length; start <= to; line++) {
    const candidate = markerLine(text, start);
    if (candidate?.empty) {
      items ??= itemLines(tree);
      if (!items.has(line)) candidates.push({ line, probe: probeAfter(candidate) });
    }
    const newline = text.indexOf("\n", start);
    if (newline === -1) break;
    start = newline + 1;
  }
  const unprobed = { bare: new Set<number>(), original: sameOffset, tree };
  if (candidates.length === 0) return unprobed;
  let probed = withProbes(
    text,
    candidates.map(({ probe }) => probe)
  );
  let probedTree = fromMarkdown(probed.source).children;
  const nested = itemLines(probedTree);
  const kept = candidates.filter(({ line }) => nested.get(line) === true);
  if (kept.length === 0) return unprobed;
  if (kept.length < candidates.length) {
    probed = withProbes(
      text,
      kept.map(({ probe }) => probe)
    );
    probedTree = fromMarkdown(probed.source).children;
  }
  const bare = new Set(kept.map(({ line }) => line));
  return { bare, original: probed.original, tree: probedTree };
}

/** Whether `node` and every block in it stay within `maxBlockNesting` with `node` `depth` blocks
 *  deep, where a quote, a list and a list item each count one, as the Proof editor's
 *  `subtreeFits` counts them. */
function fits(node: Block, depth: number): boolean {
  if (node.type !== "blockquote" && node.type !== "list" && node.type !== "listItem") return true;
  if (depth > maxBlockNesting) return false;
  for (const child of node.children) if (!fits(child, depth + 1)) return false;
  return true;
}

/** The item a selected item of one list joins on Tab, and how the numbered sublist it is put in
 *  goes on. */
interface SinkTarget {
  /** The last item that stays, and its marker. */
  other: Item | undefined;
  otherHead: ListMarker | undefined;
  /** In a numbered list, whether the next item put in `other` joins the numbered list `other`
   *  ends with, and where the paragraph it ends with ends; undefined before the first is put. */
  joins: boolean | undefined;
  paragraphEnd: number | undefined;
}

/** Tab on `item`, a selected item of `list` that stands `depth` blocks deep and whose marker
 *  `head` reads: it moves into the sublist of `target.other` at that item's content column. In a
 *  numbered list it opens that sublist at 1 where it does not join the numbered list `other` ends
 *  with. Adds the changes to `edits`, keeps `target`'s `joins` and `paragraphEnd` for the next
 *  item put in `other`, and returns whether `item` moved. */
function sinkItem(
  text: string,
  list: List,
  target: SinkTarget,
  item: Item,
  head: ListMarker,
  depth: number,
  quotes: number,
  original: (offset: number) => number,
  edits: SourceEdit[]
): boolean {
  const { other, otherHead } = target;
  // One Tab puts the item in `other`'s sublist, two blocks deeper than it stands.
  if (other === undefined || !fits(item, depth + 2)) return false;
  const by = otherHead === undefined ? 0 : otherHead.indent + otherHead.width - head.indent;
  if (list.ordered && target.joins === undefined) {
    target.joins = joinsList(text, other, head.token, quotes, original, selectionMarker);
    target.paragraphEnd = endingParagraph(other, original);
  }
  const token = target.joins === false ? `1${head.token.at(-1)}` : head.token;
  const moved =
    by === 0 ? undefined : moveItem(text, item, head, by, token, quotes, original, edits);
  if (moved === undefined) return false;
  if (target.joins === false) {
    // An item that cannot interrupt the paragraph becomes more of it, which then runs to the
    // item's end. Any other opens the list the next item joins.
    if (continuesParagraph(text, head, target.paragraphEnd)) target.paragraphEnd = moved.end;
    else target.joins = true;
  }
  return true;
}

/** Tab and Shift+Tab over the selection `from`..`to` (`selectionTabEdit`). The moves read an end
 *  inside a construct the list keys keep whole at its nearer edge (`unitEdge`), and an end in a
 *  mark's delimiters, or at an edge of its marked words, at the edge of the mark it stands next
 *  to, outside it (`splitMarks`), as the Proof editor, which has no place in delimiters, reads it:
 *  an end in the closing delimiters of a mark that ends a paragraph stands at the paragraph's end
 *  and selects none of its words. `map` keeps such an end where the person put it, moved only with
 *  the text the key changes; an end before its item's words on its marker line it puts where the
 *  editor's caret stands (`selectionTabEdit`). A caret is `listTabEdit`'s. */
export function listSelectionTabEdit(
  text: string,
  from: number,
  to: number,
  outdent: boolean
): ListTabEdit | undefined {
  if (from === to) return listTabEdit(text, from, outdent);
  const tree = fromMarkdown(text, ITEM_WORDS).children;
  const fromWords = wordsAt(tree, from);
  const toWords = wordsAt(tree, to);
  return selectionTabEdit(
    text,
    splitMarks(text, fromWords, unitEdge(text, fromWords, from)).place,
    splitMarks(text, toWords, unitEdge(text, toWords, to)).place,
    outdent,
    tree
  );
}

/** Maps selection ends in marker lines to item words, then plans selected sibling runs from one
 *  tree and re-indents each moved subtree once. A marker-only selection becomes a caret at the
 *  words and moves that item. Descendants of moved items are never revisited. Lifts adopt
 *  following siblings, and the blocks after their list in its parent item, under the last lifted
 *  item. The disjoint source edits share one replacement and position map, so the browser owns
 *  a single insertText and Undo. `map` puts an end that stood before its item's words on their
 *  line where the Proof editor's caret stands, which has no place there: at their start, past the
 *  opening delimiters of the marks they open with (`afterOpeners`), so typing over the selection
 *  keeps the marker; any other end it keeps. `plain` is the tree of `text`. */
function selectionTabEdit(
  text: string,
  givenFrom: number,
  givenTo: number,
  outdent: boolean,
  plain: readonly Block[]
): ListTabEdit | undefined {
  if (givenFrom === givenTo) return listTabEdit(text, givenFrom, outdent, plain);
  // A mapped end stays on its line, so the tree of the ends as given is the tree of the mapped
  // ones.
  const { bare, original, tree } = selectionTree(text, givenFrom, givenTo, plain);
  const items = itemLines(tree);
  const from = toItemWords(text, givenFrom, items);
  const to = toItemWords(text, givenTo, items);
  const placed = (edit: ListTabEdit | undefined): ListTabEdit | undefined => {
    if (edit === undefined || (from === givenFrom && to === givenTo)) return edit;
    const fromPlace = from === givenFrom ? from : afterOpeners(text, wordsAt(plain, from), from);
    const toPlace = to === givenTo ? to : afterOpeners(text, wordsAt(plain, to), to);
    return {
      ...edit,
      map: (position) =>
        edit.map(position === givenFrom ? fromPlace : position === givenTo ? toPlace : position),
    };
  };
  if (from === to) return placed(listTabEdit(text, from, outdent, plain));
  const edits: SourceEdit[] = [];
  let touched = false;
  /** Visits only unmoved original branches; their source spans remain disjoint. `parentParagraph`
   *  is where the paragraph ends that `parent`'s line opens right after, if any (`liftItems`). */
  const visit = (
    nodes: readonly Block[],
    parent: ListMarker | undefined,
    parentParagraph: number | undefined,
    quotes: number,
    depth: number
  ): void => {
    // The last list of `nodes` with items to lift, at `nodes[pending.at]`. Its lift waits for the
    // blocks that follow it in `parent`'s item, which go into its last lifted item.
    let pending:
      | { readonly at: number; readonly lifted: readonly number[]; readonly list: List }
      | undefined;
    /** Lifts the pending list's items, with the blocks of `nodes` after it and before `end`. */
    const liftPending = (end: number) => {
      if (parent === undefined || pending === undefined) return;
      const before = edits.length;
      const after = nodes.slice(pending.at + 1, end);
      const { lifted, list } = pending;
      const lift = liftItems(
        text,
        list,
        lifted,
        parent,
        parentParagraph,
        after,
        quotes,
        original,
        edits,
        selectionMarker
      );
      if (lift === undefined) edits.length = before;
    };
    for (let at = 0; at < nodes.length; at++) {
      const node = nodes[at];
      const start = node.position?.start;
      if (start?.offset !== undefined && original(start.offset - start.column + 1) > to) break;
      if (node.type === "blockquote") {
        visit(node.children, undefined, undefined, quotes + 1, depth + 1);
      }
      if (node.type !== "list") continue;
      const lifted: number[] = [];
      // What a touched item joins on Tab (`sinkItem`): no item before the list's first stays.
      const target: SinkTarget = {
        joins: undefined,
        other: undefined,
        otherHead: undefined,
        paragraphEnd: undefined,
      };
      for (let index = 0; index < node.children.length; index++) {
        const item = node.children[index];
        // The selection touches no item whose line starts after the selection's end, nor any
        // item after that one.
        const start = item.position?.start;
        if (start?.offset !== undefined && original(start.offset - start.column + 1) > to) break;
        const head = selectionMarker(text, item, quotes, original);
        const selected = touchesItem(text, item, head, original, from, to);
        if (selected) touched = true;
        // Selected parents carry their descendants; revisit only items that stay.
        if (selected && head !== undefined) {
          if (outdent) {
            if (parent !== undefined && parent.indent !== head.indent) {
              lifted.push(index);
              continue;
            }
          } else if (sinkItem(text, node, target, item, head, depth + 2, quotes, original, edits)) {
            continue;
          }
        }
        // An item after a lifted one moves under it, and nothing in it is touched: the selection
        // reaches it only across its own first paragraph.
        if (lifted.length > 0) continue;
        // A bare marker is an item only as itself: CommonMark reads it as more of the item before
        // it, so the items next to it and in it move by that item.
        const isBare = item.position !== undefined && bare.has(item.position.start.line);
        if (!isBare) {
          target.other = item;
          target.otherHead = head;
          target.joins = undefined;
          target.paragraphEnd = undefined;
        }
        if (isBare) {
          visit(item.children, parent, parentParagraph, quotes, depth);
        } else {
          // An item whose marker follows `parent`'s on their line shares the line's paragraph
          // (`lineParagraph`).
          const opening =
            head?.split === undefined
              ? paragraphBeforeList(node.children[index - 1], nodes[at - 1], original)
              : parentParagraph;
          visit(item.children, head, opening, quotes, depth + 2);
        }
      }
      if (parent !== undefined && lifted.length > 0) {
        // By then this list stands in the pending list's last lifted item, and the Proof editor
        // lifts its items out of that item with the blocks after it: the pending list takes
        // only the blocks up to this one.
        liftPending(at);
        pending = { at, lifted, list: node };
      }
    }
    liftPending(nodes.length);
  };
  visit(tree, undefined, undefined, 0, 0);
  if (!touched) return undefined;
  if (edits.length === 0) {
    return placed({ end: from, map: (position) => position, replacement: "", start: from });
  }
  // A sort keeps the order of edits at one offset: an indent put in before the marker it moves.
  edits.sort((a, b) => a.start - b.start);
  return placed(joinEdits(text, edits[0].start, edits[edits.length - 1].end, edits));
}

/** The newline key's edit of a box's text: `text` for `start`..`end`, and the caret's offset in
 *  the new text. */
interface NewlineEdit extends SourceEdit {
  readonly caret: number;
}

/** The column, after its quotes, where the content of the item whose marker `head` reads starts:
 *  CommonMark puts it one column past a marker that ends its line. */
function contentIndent(head: ListMarker): number {
  const blankStart = head.at + head.token.length + head.padding.length === head.end;
  return head.indent + (blankStart ? head.token.length + 1 : head.width);
}

/** Moves each later line, up to `end`, of the item whose marker `head` reads inside `quotes`
 *  quotes so that it stays in the item the newline key starts on a new marker line, by adding the
 *  moves to `edits`: each line after the one that holds `after`, the marker line or the last of
 *  a sublist the new marker line has taken (`listNewlineEdit`). Where that marker line
 *  holds no words (`blankLine`), the lines the item reads lazily right after its marker line,
 *  those left of its content column or short of some of its quotes, can fall out of the list:
 *  each moves to that column plus `shift`, the width a wider number or a wider padding adds,
 *  after the marker line's quotes where it lacks them. Where it holds words, those lines go on
 *  with its paragraph and stay. A later line at or past the content column moves right by
 *  `shift`. A blank line stays, and so does a lazy line after a line at the content column: it
 *  continues the paragraph that line opens. */
function shiftLaterLines(
  text: string,
  head: ListMarker,
  end: number,
  shift: number,
  quotes: number,
  edits: SourceEdit[],
  blankLine: boolean,
  after = head.end
): void {
  const content = contentIndent(head);
  const markerLineStart = head.at - head.indentEnd;
  let lazy = blankLine;
  let at = text.indexOf("\n", after) + 1;
  while (at > 0 && at < end) {
    const newline = text.indexOf("\n", at);
    const line = text.slice(at, newline === -1 ? text.length : newline);
    const indent = indentation(line, quotes);
    // A line holds every quote when reading them all goes further than reading one fewer.
    const quoted = quotes === 0 || indent.prefixEnd > quotePrefixLength(line, quotes - 1);
    if (/^[ \t]*\r?$/.test(line.slice(indent.indentEnd))) lazy = false;
    else if (lazy && (!quoted || indent.indent < content)) {
      const needsQuoteSpace = quoted ? indent.needsQuoteSpace : head.needsQuoteSpace;
      const spaces = " ".repeat(content + shift + (needsQuoteSpace ? 1 : 0));
      edits.push(
        quoted
          ? { end: at + indent.indentEnd, start: at + indent.prefixEnd, text: spaces }
          : {
              end: at + indent.indentEnd,
              start: at,
              text: text.slice(markerLineStart, markerLineStart + head.prefixEnd) + spaces,
            }
      );
    } else {
      lazy = false;
      if (shift > 0 && indent.indent >= content) {
        const place = at + indent.indentEnd;
        edits.push({ end: place, start: place, text: " ".repeat(shift) });
      }
    }
    at = newline + 1;
  }
}

/** Where the newline key's new marker line goes in the item whose marker `head` reads, whose
 *  marker line ends at `head.end`, and which ends at `end` inside `quotes` quotes (`place`): right
 *  there, or, where blank lines follow that line and the item goes on after them, at the end of
 *  the last blank line. A marker that ends its line before a blank line starts an empty item,
 *  which would hold none of what follows. Where what follows them is a sublist whose first item
 *  cannot interrupt a paragraph (`interruptsParagraph`), such as an empty item, the words typed on
 *  a marker line right before that sublist would read its first item as more of their paragraph:
 *  there `place` is right after the item's line, and `sublist` reads that first item's marker,
 *  which the new marker line takes in place of the blank lines, but for a task's new item, which
 *  goes before them with its box (`listNewlineEdit`). */
function newItemPlace(
  text: string,
  head: ListMarker,
  end: number,
  quotes: number
): { readonly place: number; readonly sublist?: ListMarker } {
  let place = head.end;
  let at = text.indexOf("\n", head.end) + 1;
  while (at > 0 && at < end) {
    if (holdsWords(text, at, quotes)) {
      // After a blank line, a marker indented less than code past the item's content column
      // opens a sublist.
      const next = place === head.end ? undefined : markerLine(text, at, quotes);
      return next !== undefined &&
        next.indent < contentIndent(head) + 4 &&
        !interruptsParagraph(next)
        ? { place: head.end, sublist: next }
        : { place };
    }
    place = text.indexOf("\n", at);
    at = place + 1;
  }
  return { place: head.end };
}

/** The list `item` holds right after its first block, where CommonMark reads one whose first
 *  item's marker stands at `at` in `text`, as the sublist after an item's words that
 *  `newItemPlace` finds; undefined anywhere else, as where that marker stands in code.
 *  `original` maps an offset of the source `item` was parsed from onto `text`. */
function sublistAt(item: Item, at: number, original: (offset: number) => number): List | undefined {
  const list = item.children[1];
  const start = list?.position?.start.offset;
  return list?.type === "list" && start !== undefined && original(start) === at ? list : undefined;
}

/** Whether the line that starts at `at` holds anything after its first `quotes` quotes. */
function holdsWords(text: string, at: number, quotes: number): boolean {
  const newline = text.indexOf("\n", at);
  const line = text.slice(at, newline === -1 ? text.length : newline);
  return !/^[ \t]*\r?$/.test(line.slice(indentation(line, quotes).indentEnd));
}

/** The newline key on an empty item, one that holds nothing beyond its marker line, whose line
 *  starts at `start` and whose marker `head` reads, as the Proof editor's Enter in an empty item.
 *  The last item of a sublist moves out one level as Shift+Tab moves it (`itemTabEdit`), and the
 *  caret ends at the end of its marker line. A bare marker gets the space after it that typing
 *  into the item needs, and an empty task stays a task with an unchecked box and a space after
 *  it, as the editor lifts one, so the words typed there are the task's. Where the parent item
 *  holds blocks after the sublist, they go in an item of their own right after the moved item, as
 *  the editor's lift puts them, with no blank line between the two, and none between the moved
 *  item and the item before it where it goes on the parent's list (`liftItems`). Any other empty
 *  item loses its marker, a task's box with it, and its line becomes a paragraph line: in a
 *  sublist, of the parent item, at that item's content column; at the first level, outside the
 *  list. A blank line, inside the item's quotes, then goes between that line and each line with
 *  words right before and after it, so the words typed there are a paragraph of their own and the
 *  list items around it stay items. The caret ends on that line, after its indent. Where the
 *  item's marker follows its parent's on the line, that line is the parent's marker line, and the
 *  caret ends where the item's marker was: the words typed there are the parent's. */
function emptyItemEdit(
  text: string,
  start: number,
  located: LineItem,
  head: ListMarker
): NewlineEdit {
  const { found, original } = located;
  if (found.parent !== undefined && found.list.children.at(-1) === found.item) {
    const lift = itemTabEdit(text, start, located, true, true);
    if (lift !== undefined && !changesNothing(lift)) {
      // What follows the marker, nothing or a task's box and blanks, ends the moved line as it
      // was: the lift moves only the indent and the marker before it.
      const rest = text.slice(head.at + head.token.length + head.padding.length, head.end);
      const moved = rest === "" ? (head.padding === "" ? " " : "") : `[ ]${rest.slice(3) || " "}`;
      const lineEnd = lift.map(head.end) - lift.start;
      const restStart = lineEnd - rest.length;
      return {
        caret: lift.start + restStart + moved.length,
        end: lift.end,
        start: lift.start,
        text: `${lift.replacement.slice(0, restStart)}${moved}${lift.replacement.slice(lineEnd)}`,
      };
    }
  }
  if (/[^ \t]/.test(text.slice(start + head.prefixEnd, head.at))) {
    return { caret: head.at, end: head.end, start: head.at, text: "" };
  }
  const from = start + head.prefixEnd;
  let indent = "";
  if (found.parent !== undefined) {
    const parent = marker(text, found.parent, found.quotes, original);
    indent =
      parent === undefined
        ? text.slice(from, head.at)
        : " ".repeat(Math.max(0, parent.baseColumn + contentIndent(parent) - head.baseColumn));
  }
  const blank = quotedBlankLine(text, start, head);
  // The line before is the one that holds the line break before `start`.
  const above = start > 0 && holdsWords(text, lineStart(text, start - 1), found.quotes);
  const next = text.indexOf("\n", head.end) + 1;
  const edits: SourceEdit[] = above ? [{ end: start, start, text: blank }] : [];
  edits.push({ end: head.end, start: from, text: indent });
  if (next > 0 && holdsWords(text, next, found.quotes)) {
    edits.push({ end: next, start: next, text: blank });
  }
  const joined = joinEdits(text, edits[0].start, edits[edits.length - 1].end, edits);
  return {
    caret: from + (above ? blank.length : 0) + indent.length,
    end: joined.end,
    start: joined.start,
    text: joined.replacement,
  };
}

/** The marker at `at` of an item that stands in the item whose marker opens the line that starts
 *  at `start`, inside `quotes` quotes, as `markerLine` reads a marker that opens its line: the
 *  markers before it count as the spaces of its indent. */
function innerMarker(
  text: string,
  start: number,
  at: number,
  quotes: number
): ListMarker | undefined {
  const own = markerLine(text, at, 0);
  if (own?.at !== at) return undefined;
  const { baseColumn, needsQuoteSpace, prefixEnd } = indentation(text.slice(start, at), quotes);
  const indent = columns(text.slice(start + prefixEnd, at), baseColumn) - baseColumn;
  return {
    ...own,
    baseColumn,
    indent,
    indentEnd: at - start,
    needsQuoteSpace,
    prefixEnd,
    width: markerWidth(own.token, own.padding, baseColumn + indent),
  };
}

/** The item whose words the caret at `caret` stands in, on the line that starts at `start`,
 *  where the item `found` starts and `head` reads its marker; that item's marker, and what goes
 *  before a new marker of its list (`lead`). Where `found` opens with a list whose first item's
 *  marker follows `head` on the line, a caret past the place after `head`'s marker and padding
 *  stands in the inner item, as `itemPlace` reads it, and so on inward, as the Proof editor's
 *  caret stands in the inner item there; the markers before an inner item go before a new
 *  marker of its list as spaces. */
function caretItem(text: string, start: number, caret: number, found: Located, head: ListMarker) {
  let item = found;
  let itemHead = head;
  for (;;) {
    const words = itemHead.at + itemHead.token.length + itemHead.padding.length;
    const list = item.item.children[0];
    if (itemHead.empty || caret <= words || list?.type !== "list") break;
    const inner = list.children[0];
    if (inner?.position?.start.offset !== words) break;
    const innerHead = innerMarker(text, start, words, found.quotes);
    if (innerHead === undefined) break;
    item = {
      before: undefined,
      depth: item.depth + 2,
      item: inner,
      lineFirst: found,
      list,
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
 *  `start`, whose marker `candidate` reads (`locateLine`, in `tree` where given): that item, as
 *  `LineItem`, with its marker `head`, what goes before a new marker of its list (`lead`), and the
 *  words of its first paragraph (`nodes`), none where it opens with another block. */
function caretLineItem(
  text: string,
  start: number,
  caret: number,
  candidate: ListMarker,
  tree?: readonly Block[]
) {
  const located = locateLine(text, start, candidate, tree);
  if (located === undefined) return undefined;
  // The item starts before the probe `locateLine` may add, where both sources are one.
  const lineHead = marker(text, located.found.item, located.found.quotes);
  if (lineHead === undefined) return undefined;
  const { found, head, lead } = caretItem(text, start, caret, located.found, lineHead);
  const first = found.item.children[0];
  const nodes = first?.type === "paragraph" ? first.children : [];
  return { found, head, lead, nodes, original: located.original };
}

/** What goes before a marker of the list of the item whose marker `head` reads, where that marker
 *  follows other markers on the line that starts at `start` (`innerMarker`): the line's quotes,
 *  and the markers before it as spaces, so a marker after them stands at its column. */
function innerLead(text: string, start: number, head: ListMarker): string {
  const quoteSpace = head.needsQuoteSpace && head.indent > 0 ? 1 : 0;
  return `${text.slice(start, start + head.prefixEnd)}${" ".repeat(head.indent + quoteSpace)}`;
}

/** A mark of an item's words that the newline key closes before its new line and opens again
 *  after its new marker: strong, emphasis, strikethrough, a link written `[words](address)`, a
 *  full reference link `[words][label]`, whose two parts keep the label and so the address, or a
 *  code span, from `start` to `end`. `open` is its source up to its words and `close` its source
 *  after them; a code span's words leave out the space CommonMark strips from each of its ends. */
interface Mark {
  readonly start: number;
  readonly end: number;
  readonly wordsStart: number;
  readonly wordsEnd: number;
  readonly open: string;
  readonly close: string;
  readonly code: boolean;
}

/** Whether CommonMark strips a space from each end of a code span's code `code`: it has a space
 *  or a line ending at both ends and is not all of them. */
function stripsSpace(code: string): boolean {
  return /^[ \r\n]/.test(code) && /[ \r\n]$/.test(code) && /[^ \r\n]/.test(code);
}

/** The mark `node` is (`Mark`), or undefined for any other node of a paragraph's words. */
function markOf(text: string, node: Inline): Mark | undefined {
  const start = node.position?.start.offset;
  const end = node.position?.end.offset;
  if (start === undefined || end === undefined) return undefined;
  let wordsStart: number;
  let wordsEnd: number;
  if (node.type === "inlineCode") {
    const fence = /^`*/.exec(text.slice(start, end))?.[0].length ?? 0;
    const pad = stripsSpace(text.slice(start + fence, end - fence)) ? 1 : 0;
    wordsStart = start + fence + pad;
    wordsEnd = end - fence - pad;
  } else if (
    node.type === "strong" ||
    node.type === "emphasis" ||
    node.type === "delete" ||
    (node.type === "link" && text[start] === "[") ||
    (node.type === "linkReference" && node.referenceType === "full")
  ) {
    wordsStart = node.children[0]?.position?.start.offset ?? start + 1;
    wordsEnd = node.children.at(-1)?.position?.end.offset ?? wordsStart;
  } else {
    return undefined;
  }
  return {
    close: text.slice(wordsEnd, end),
    code: node.type === "inlineCode",
    end,
    open: text.slice(start, wordsStart),
    start,
    wordsEnd,
    wordsStart,
  };
}

/** The first of the words `nodes` whose source, from `start` to `end`, `holds` reads as holding
 *  the place its caller looks for, each caller saying whether a node's edges count; undefined
 *  where none does. */
function nodeAt(
  nodes: readonly Inline[],
  holds: (start: number, end: number) => boolean
): Inline | undefined {
  return nodes.find(({ position }) => {
    const start = position?.start.offset;
    const end = position?.end.offset;
    return start !== undefined && end !== undefined && holds(start, end);
  });
}

/** Where the newline key splits the words `nodes` of an item's first paragraph for a caret at
 *  `offset`, which stands in no construct the list keys keep whole (`unitEdge`), and the
 *  marks it splits there (`Mark`), outermost first. The editor has no place in a mark's
 *  delimiters, and the edges of marked words are places outside the mark: an offset in an opening
 *  delimiter or at the start of the marked words moves before the mark, and one at their end or
 *  in a closing delimiter after it. */
function splitMarks(text: string, nodes: readonly Inline[], offset: number) {
  let place = offset;
  let level = nodes;
  const marks: Mark[] = [];
  for (;;) {
    const node = nodeAt(level, (start, end) => start < place && place < end);
    // Text and a line break hold no mark, and a unit no place.
    const mark = node === undefined ? undefined : markOf(text, node);
    if (node === undefined || mark === undefined) return { marks, place };
    if (place <= mark.wordsStart || place >= mark.wordsEnd) {
      // The place next to the mark can stand at the edge of an outer mark's words.
      place = place <= mark.wordsStart ? mark.start : mark.end;
      marks.length = 0;
      level = nodes;
    } else {
      marks.push(mark);
      if (!("children" in node)) return { marks, place };
      level = node.children;
    }
  }
}

/** Whether `words`, a part of the words of the code span `mark`, read as its code with the span's
 *  own delimiters around them alone, as GFM reads a code span: a backtick at either end would join
 *  the fence, a run of as many backticks as the fence would close the span, and CommonMark strips
 *  a space from each end only where the span's own delimiters hold the space it strips. */
function codeReads(mark: Mark, words: string): boolean {
  const fence = /^`*/.exec(mark.open)?.[0].length ?? 0;
  const padded = mark.open.length > fence;
  const code = padded ? ` ${words} ` : words;
  if (/^`|`$/.test(code) || words.match(/`+/g)?.some((run) => run.length === fence)) return false;
  return stripsSpace(code) === padded;
}

/** Whether the newline key's split of the code span `mark` at `offset`, inside its words, would
 *  change the code: where a part does not read as its code alone (`codeReads`), and where the
 *  marker line ends inside the span with no more of its words on the line, since the editor
 *  keeps that line break in the code, which the line after a new marker would not start with. */
function codeSplitChanges(text: string, mark: Mark, offset: number): boolean {
  const lineEnd = text.indexOf("\n", offset);
  if (
    lineEnd !== -1 &&
    lineEnd < mark.wordsEnd &&
    /^[ \t]*\r?$/.test(text.slice(offset, lineEnd))
  ) {
    return true;
  }
  const before = text.slice(mark.wordsStart, offset);
  return !codeReads(mark, before) || !codeReads(mark, text.slice(offset, mark.wordsEnd));
}

/** A backslash and the ASCII punctuation character it escapes, or a character reference as
 *  CommonMark reads one: `&`, then a name of up to 31 letters and digits (group 1), `#` and up to
 *  seven digits, or `#x` and up to six hexadecimal digits, then `;`. A name is a reference only
 *  where HTML names a character so (`decodeNamedCharacterReference`); an escaped `&` is no
 *  reference's start, so the escape comes first. */
const ESCAPE_OR_REFERENCE =
  /\\[!-/:-@[-`{-~]|&(?:([0-9A-Za-z]{1,31})|#[0-9]{1,7}|#[xX][0-9A-Fa-f]{1,6});/g;

/** The start and end of the construct of the words `nodes` around `offset` that the list keys keep
 *  whole, as one unit: one the Proof editor has no place inside, a picture, an inline HTML tag,
 *  an escape or a character reference, which the editor holds as the one character it stands
 *  for; one whose parts the editor writes as links of their own, which the box would have to
 *  write anew, an autolink written `<address>`, a bare web address, or a collapsed `[words][]` or
 *  shortcut `[words]` reference link, whose words are its label; and a code span whose split
 *  there would change its code (`codeSplitChanges`). Undefined where `offset` stands in none, at
 *  its edges included. */
function unitAround(
  text: string,
  nodes: readonly Inline[],
  offset: number
): readonly [number, number] | undefined {
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined || offset <= start || offset >= end) continue;
    if (node.type === "text") {
      for (const found of text.slice(start, end).matchAll(ESCAPE_OR_REFERENCE)) {
        const at = start + found.index;
        if (offset <= at) break;
        const until = at + found[0].length;
        if (offset >= until) continue;
        const named = found[1];
        if (named === undefined || decodeNamedCharacterReference(named) !== false)
          return [at, until];
      }
      return undefined;
    }
    if (node.type === "inlineCode") {
      const mark = markOf(text, node);
      const inWords = mark !== undefined && mark.wordsStart < offset && offset < mark.wordsEnd;
      return inWords && codeSplitChanges(text, mark, offset) ? [start, end] : undefined;
    }
    if (
      node.type === "image" ||
      node.type === "imageReference" ||
      node.type === "html" ||
      (node.type === "linkReference" && node.referenceType !== "full") ||
      (node.type === "link" && text[start] !== "[")
    ) {
      return [start, end];
    }
    return "children" in node ? unitAround(text, node.children, offset) : undefined;
  }
  return undefined;
}

/** Where the caret stands for `offset` in the words `nodes`: inside a construct the list keys
 *  keep whole (`unitAround`), at its nearer edge, its start where both are as near or where its
 *  end lies past `lineEnd`; anywhere else, at `offset`. */
function unitEdge(
  text: string,
  nodes: readonly Inline[],
  offset: number,
  lineEnd = Number.POSITIVE_INFINITY
): number {
  const unit = unitAround(text, nodes, offset);
  if (unit === undefined) return offset;
  const [start, end] = unit;
  return offset - start <= end - offset || end > lineEnd ? start : end;
}

/** Where the words typed at `offset`, the start of an item's words `nodes`, take the marks the
 *  Proof editor's typing there takes: past the opening delimiters of each strong, emphasis,
 *  strikethrough, link `[words](address)` and full reference link `[words][label]` that opens
 *  there, outermost first, and before a code span, whose mark the editor does not extend to words
 *  typed before it. */
function afterOpeners(text: string, nodes: readonly Inline[], offset: number): number {
  let at = offset;
  let level = nodes;
  for (;;) {
    const node = nodeAt(level, (start, end) => start <= at && at < end);
    const mark = node === undefined || node.type === "inlineCode" ? undefined : markOf(text, node);
    if (node === undefined || mark === undefined || !("children" in node)) return at;
    if (mark.start === at) at = mark.wordsStart;
    else if (at < mark.wordsStart || at >= mark.wordsEnd) return at;
    level = node.children;
  }
}

/** The words of the paragraph or heading of `nodes` whose source holds `offset`, or none. */
function wordsAt(nodes: readonly Block[], offset: number): readonly Inline[] {
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined || offset < start || offset > end) continue;
    if (node.type === "paragraph" || node.type === "heading") return node.children;
    if (node.type === "blockquote" || node.type === "list" || node.type === "listItem") {
      return wordsAt(node.children, offset);
    }
  }
  return [];
}

/** The bullet the list of the item whose marker `head` reads takes in place of its own, `*` for
 *  `-` and `-` for `*`, where that marker's line, which starts at `start`, holds nothing after the
 *  marker: where the line ends with three or more markers of that bullet, the last of them this
 *  one, as where the markers of stacked items share a line, CommonMark reads them as a thematic
 *  break and not as list items. Undefined where the line reads as items. */
function otherBullet(text: string, start: number, head: ListMarker): string | undefined {
  if (head.token !== "-" && head.token !== "*") return undefined;
  const markers = text.slice(start + head.prefixEnd, head.at + head.token.length).split(/[ \t]+/);
  let run = 0;
  while (markers.at(-1 - run) === head.token) run++;
  if (run < 3) return undefined;
  return head.token === "-" ? "*" : "-";
}

/** What the newline key does with the caret on a list item's own line, as the Proof editor's
 *  Enter does at the same place, where the editor has no place before the item's words
 *  (`itemPlace`) and none in the blanks after them, and where a caret inside a construct the list
 *  keys keep whole stands at its nearer edge, or before it where it goes on past the marker line
 *  (`unitEdge`). The item is the one whose words the caret stands in, an inner item where markers
 *  share the line (`caretItem`). It splits the item: the next item of that list, with the item's
 *  indent and kind of marker, takes what follows the caret and every later line the item held. A
 *  numbered item counts on. After a task's words, or inside them, the new item gets an empty
 *  box. Inside marked words, each mark the caret stands in closes before the new line and opens
 *  again after the new marker (`splitMarks`); outside a code span, which keeps its blanks, the
 *  marks close before GFM's Unicode whitespace before the caret and open again after it after
 *  the caret. That whitespace starts the new item's words, after a task's new box, and the caret
 *  ends before it. Only leading spaces and tabs after the marker widen its padding; where padding
 *  reaches five columns, which CommonMark reads as one, those spaces and tabs go. Where no
 *  whitespace comes first, the caret ends past the opening delimiters of the new item's marks
 *  (`afterOpeners`), so the words typed there take those marks, as in the editor, but before a
 *  code span's, which the editor does not extend to words typed before it. At the start of the
 *  words, the new item takes all of them, a task's box with them, and the item left before the
 *  caret gets the empty box; where the line that item leaves opens right after a paragraph
 *  (`lineParagraph`), which an item with nothing after its marker cannot interrupt, nor a line of
 *  markers that ends with one, as where markers share the line, a blank line goes before it
 *  (`followsParagraph`); where the line it leaves ends with three or more markers of one
 *  bullet, which CommonMark reads as a thematic break, the list takes the other bullet on that
 *  line, on the new marker and on each later item (`otherBullet`), so GFM reads the editor's
 *  items. The caret ends at the start of the words the new item takes, past their marks' opening
 *  delimiters. At the end of the words the new item's marker line holds none, and the caret ends
 *  at its end; a mark that goes on past the line closes at the end of its words there and opens
 *  again where the new item's words start, on the next line. On a blank marker line, nothing
 *  after the marker but maybe a task's box, of an item that holds more, the line keeps an empty
 *  item and the new item takes the box as it is. The lines the item reads lazily right
 *  after its marker line, which can fall out of the list after a new marker line with no words,
 *  move to the item's content column inside its quotes (`shiftLaterLines`). Where the next
 *  number is wider, or blanks widen the padding, they and the item's later lines at or past its
 *  content column move right by as much, so all of them stay in the new item. Where blank lines
 *  follow the item's marker line and the item goes on after them, a new marker line with no
 *  words goes after them, right before that content. Where that content is a sublist whose first
 *  item cannot interrupt a paragraph (`newItemPlace`), an empty item or one numbered other than
 *  1, the new marker line instead takes that item's marker, in place of the blank lines, right
 *  after the new marker and the item's own padding, at the new item's content column, as in
 *  `- - `, which is how the editor writes an item that opens with a sublist, and the caret ends
 *  before that marker, where words typed go on the new item's line and that marker moves under
 *  them (`listTypingEdit`). Each item of the sublist moves to that column with its lines, as
 *  Shift+Tab moves the items it adopts, so the sublist keeps its items and theirs, wherever each
 *  was written, and the blocks after it stay where they are but for a wider number's move, at the
 *  new item's content column, so they stay in the new item.
 *  After a task, whose new item gets an empty box, that box would make the marker after it words,
 *  so there the new marker line, with its box, goes right after the item's line and the blank
 *  lines stay after it: the box gives the new item content, so the item goes on past the blank
 *  lines and holds the sublist, and the words typed after the box are the task's, as in the
 *  editor. So does the new marker line of any item where CommonMark reads no list there, as where
 *  the marker stands in code.
 *  An empty item, one that holds nothing beyond its marker line, is `emptyItemEdit`'s. Undefined
 *  after item 999999999, the largest number CommonMark reads, and where a split of a mark would
 *  leave it nothing but blanks on one side: there the newline is the browser's own. */
export function listNewlineEdit(text: string, caret: number): NewlineEdit | undefined {
  const start = lineStart(text, caret);
  const candidate = markerLine(text, start);
  if (candidate === undefined || caret > candidate.end) return undefined;
  const located = caretLineItem(text, start, caret, candidate);
  if (located === undefined) return undefined;
  const { found, head, lead, nodes, original } = located;
  const itemEnd = found.item.position?.end.offset;
  if (itemEnd === undefined) return undefined;
  const end = original(itemEnd);
  if (head.empty && end <= head.end) return emptyItemEdit(text, start, located, head);
  // After 999999999 the newline is the browser's own (`nextMarker`).
  const nextToken = nextMarker(head.token);
  if (nextToken === undefined) return undefined;
  let token = nextToken;
  const words = head.at + head.token.length + head.padding.length;
  // A task with words gives a new item an empty box.
  const box = head.empty ? null : /^\[[ xX]\]([ \t]+)/.exec(text.slice(words, head.end));
  const emptyBox = box === null ? "" : `[ ]${box[1]}`;
  // Where the item's words start, after a task's box.
  const boxEnd = words + (box?.[0].length ?? 0);
  // A bare marker gets the space after it that typing into the new item needs.
  const padding = head.padding === "" ? " " : head.padding;
  const { marks, place } = splitMarks(
    text,
    nodes,
    unitEdge(text, nodes, itemPlace(text, head, caret), head.end)
  );
  const inner = marks.at(-1);
  const closers = marks
    .map((mark) => mark.close)
    .reverse()
    .join("");
  const openers = marks.map((mark) => mark.open).join("");
  const atEnd = /^[ \t]*$/.test(text.slice(place, head.end));
  // A split at the start of the words leaves the marker line with no words, which can read as a
  // thematic break (`otherBullet`); the list then takes the other bullet.
  const bullet =
    !atEnd && place <= boxEnd && box === null ? otherBullet(text, start, head) : undefined;
  if (bullet !== undefined) token = bullet;
  const newMarker = `\n${lead}${token}${padding}`;
  const column = head.baseColumn + head.indent;
  const edits: SourceEdit[] = [];
  // The padding that sets the new item's content column: the new marker's own, and the blanks
  // after the caret where they widen it.
  let newPadding = padding;
  // Where the new marker line has taken the first marker of a sublist, where that sublist ends:
  // the item's later lines are those after it.
  let joinedEnd: number | undefined;
  let reopenLater = atEnd;
  let lineCaret: number;
  if (atEnd) {
    let closed = 0;
    if (inner !== undefined) {
      const before = text.slice(inner.wordsStart, place);
      const cut = inner.wordsStart + before.replace(/[\p{Zs}\t\n\f\r]+$/u, "").length;
      if (cut === inner.wordsStart) return undefined;
      edits.push({ end: cut, start: cut, text: closers });
      closed = closers.length;
    }
    // A blank marker line's own box, if any, goes on to the new item's line, after its marker.
    const { place: split, sublist } = head.empty
      ? { place: words, sublist: undefined }
      : newItemPlace(text, head, end, found.quotes);
    // Before a sublist whose first item cannot interrupt a paragraph (`newItemPlace`), and which
    // CommonMark reads as the item's list after its words (`sublistAt`), the new marker takes that
    // item's marker on its line, in place of the line break, the blank lines and that line's
    // quotes and indent, as the editor writes an item that opens with a sublist: right after the
    // new marker's padding, the item's own, at the new item's content column. Each item of the
    // sublist moves to that column, and its later lines as far as its content, as Shift+Tab moves
    // the items it adopts (`moveItem`), so items written further left or right stay in it; a lazy
    // line moves as far as its blanks allow and stays more of its paragraph. The blocks after the
    // sublist stay where they are but for a wider number's move (`shiftLaterLines`), at the new
    // item's content column, so they stay in the new item. A task's new box would make the inner
    // marker words, so after a task the new marker line, box and all, goes right after the item's
    // line, before the blank lines, and the box keeps the item open past them.
    const width = markerWidth(token, padding, column);
    const list =
      sublist === undefined || box !== null
        ? undefined
        : sublistAt(found.item, sublist.at, original);
    const listEnd = list?.position?.end.offset;
    if (sublist !== undefined && list !== undefined && listEnd !== undefined) {
      const line = `\n${lead}${token}${" ".repeat(width - token.length)}`;
      edits.push({ end: sublist.at, start: split, text: line });
      // The new item's content column, where each item of the sublist goes.
      const content = column + width;
      for (const [index, item] of list.children.entries()) {
        const itemHead = marker(text, item, found.quotes, original);
        const itemEnd = item.position?.end.offset;
        if (itemHead === undefined || itemEnd === undefined) return undefined;
        if (index === 0) {
          // The first item's marker follows the new marker on its line; its later lines move as
          // far as its content does.
          const moved = content + markerWidth(itemHead.token, itemHead.padding, content);
          const shift = moved - itemHead.baseColumn - itemHead.indent - itemHead.width;
          shiftLines(text, itemHead.end, original(itemEnd), shift, found.quotes, edits);
        } else {
          const indent = content - itemHead.baseColumn - (itemHead.needsQuoteSpace ? 1 : 0);
          const by = indent - itemHead.indent;
          moveItem(text, item, itemHead, by, itemHead.token, found.quotes, original, edits);
        }
      }
      joinedEnd = original(listEnd);
      // The caret ends right before the inner marker, at the start of the new item's words.
      lineCaret = split + closed + line.length;
    } else {
      const line = `${newMarker}${emptyBox}`;
      edits.push({ end: split, start: split, text: line });
      // The caret ends at the end of the new marker line, after the box a blank marker line
      // passes on.
      lineCaret = (head.empty ? head.end : split) + closed + line.length;
    }
  } else if (place <= boxEnd) {
    // The emptied item, its line cut at `words`, cannot interrupt the paragraph that line opens
    // right after, unless it keeps a box: nor can the line of markers it ends.
    const opening = lineParagraph(found, original);
    const blank =
      box === null && followsParagraph(text, head, opening)
        ? quotedBlankLine(text, start, head)
        : "";
    if (blank !== "") edits.push({ end: start, start, text: blank });
    if (bullet !== undefined) {
      edits.push({ end: head.at + head.token.length, start: head.at, text: bullet });
    }
    // The box goes on with the words, after the new marker.
    const line = `${emptyBox}${newMarker}`;
    edits.push({ end: words, start: words, text: line });
    lineCaret = boxEnd + blank.length + line.length + afterOpeners(text, nodes, boxEnd) - boxEnd;
  } else {
    // The editor's caret stands before the blanks after it, at the start of the new item's
    // words, so the blanks go after the new marker, and after a task's new box, and the caret
    // ends before them. GFM's flanking rules use Unicode whitespace, unlike list padding, which
    // uses only spaces and tabs. Non-code marks close before the whitespace before the caret and
    // reopen after the whitespace after it; a code span keeps it. After a task's new box all of
    // it is words and moves nothing. After a marker only the leading spaces and tabs widen its
    // padding (`markerWidth`), so later lines move right as far. Padding that reaches five columns
    // is one column to CommonMark, and the rest code, so there only those spaces and tabs go;
    // Unicode whitespace after them stays as words before the reopened marks.
    let cut = place;
    const blanks = inner?.code
      ? ""
      : ((inner === undefined ? /^[ \t]*/ : /^[\p{Zs}\t\f\r]*/u).exec(
          text.slice(place, head.end)
        )?.[0] ?? "");
    const resume = place + blanks.length;
    if (inner !== undefined && !inner.code) {
      const before = text.slice(inner.wordsStart, place);
      cut = inner.wordsStart + before.replace(/[\p{Zs}\t\n\f\r]+$/u, "").length;
      if (cut === inner.wordsStart || resume === inner.wordsEnd) return undefined;
    }
    const paddingEnd = /^[ \t]*/.exec(blanks)?.[0].length ?? 0;
    const widened = `${padding}${blanks.slice(0, paddingEnd)}`;
    const widens =
      box === null && markerWidth(token, widened, column) > markerWidth(token, padding, column);
    if (widens) newPadding = widened;
    const kept = box !== null || widens ? blanks : blanks.slice(paddingEnd);
    const line = `${closers}${text.slice(cut, place)}${newMarker}${emptyBox}`;
    // A non-code mark cannot open immediately before the remaining whitespace's line break.
    reopenLater = inner !== undefined && !inner.code && resume === head.end;
    edits.push({ end: resume, start: cut, text: `${line}${kept}${reopenLater ? "" : openers}` });
    lineCaret = cut + line.length;
    // With no blank first, the words typed there take the marks the new item's words open with,
    // but the editor's code mark does not reach words typed right before the code.
    if (kept === "" && !reopenLater) {
      const reopened = openers.length - (inner?.code ? inner.open.length : 0);
      lineCaret += reopened + afterOpeners(text, nodes, resume) - resume;
    }
  }
  const shift = markerWidth(token, newPadding, column) - head.width;
  const blankLine = atEnd && joinedEnd === undefined;
  shiftLaterLines(text, head, end, shift, found.quotes, edits, blankLine, joinedEnd);
  if (bullet !== undefined) {
    // The later items of the list take the other bullet too, so they stay in it.
    const items = found.list.children;
    for (let index = items.indexOf(found.item) + 1; index < items.length; index++) {
      const later = marker(text, items[index], found.quotes, original);
      if (later === undefined) return undefined;
      edits.push({ end: later.at + later.token.length, start: later.at, text: bullet });
    }
  }
  if (reopenLater && inner !== undefined) {
    // Reopen at the next words, after each line's indent, any move of it, and non-code whitespace.
    let next = text.indexOf("\n", head.end) + 1;
    let at = next;
    while (next > 0 && next < inner.wordsEnd) {
      const nextEnd = text.indexOf("\n", next);
      const line = text.slice(next, nextEnd === -1 ? text.length : nextEnd);
      const indent = indentation(line, found.quotes).indentEnd;
      const blanks = inner.code
        ? 0
        : (/^[\p{Zs}\t\f\r]*/u.exec(line.slice(indent))?.[0].length ?? 0);
      at = next + indent + blanks;
      if (nextEnd === -1 || at < nextEnd) break;
      next = nextEnd + 1;
    }
    edits.push({ end: at, start: at, text: openers });
    edits.sort((a, b) => a.start - b.start);
  }
  const joined = joinEdits(text, edits[0].start, edits[edits.length - 1].end, edits);
  return { caret: lineCaret, end: joined.end, start: joined.start, text: joined.replacement };
}

/** Whether CommonMark lets the item whose marker `head` reads start on the line right after a
 *  paragraph's, rather than read it as more of the paragraph's words or, for a bare `-`, as a
 *  setext underline: an item with something after its marker, a task's box alone included, and
 *  in a numbered list only an item numbered 1, written with one digit. */
function interruptsParagraph(head: ListMarker): boolean {
  const blankStart = head.at + head.token.length + head.padding.length === head.end;
  return !blankStart && (/^[-+*]$/.test(head.token) || /^1[.)]$/.test(head.token));
}

/** Whether the item `found`, whose marker `head` reads, has its words start at `place` and its
 *  content open right there with its sublist. */
function opensSublist({ found, head }: { found: Located; head: ListMarker }, place: number) {
  const sublist = found.item.children[0];
  return (
    head.at + head.token.length + head.padding.length === place &&
    sublist?.type === "list" &&
    sublist.children[0]?.position?.start.offset === place
  );
}

/** Where typing at `caret` writes the words of an item whose content opens, on its own marker
 *  line, with the marker of the first item of its sublist, as after the first `- ` of `- - Bravo`
 *  (`listTypingEdit`): the start of the caret's line, `start`, the start of those words, `place`,
 *  and the inner marker that stands there, `inner`. Undefined anywhere else. */
function sublistOpening(text: string, caret: number) {
  const start = lineStart(text, caret);
  const candidate = markerLine(text, start);
  if (candidate === undefined) return undefined;
  // Every insertion of typing comes here, so the place is read from the line alone before any
  // parse: a marker right at the place, past the line's first. A caret before the words of the
  // line's first marker stands at their start.
  const place = Math.max(caret, candidate.at + candidate.token.length + candidate.padding.length);
  const next = markerLine(text, place, 0);
  if (next?.at !== place) return undefined;
  // The item whose words start at the place, an inner one where three markers share the line.
  let located = caretLineItem(text, start, place, candidate);
  if (located === undefined) return undefined;
  if (!opensSublist(located, place)) {
    // CommonMark read the marker at the place as the item's words: an empty item's marker, with
    // a blank and nothing after it, is probed.
    const words = located.found.item.children[0];
    if (
      words?.type !== "paragraph" ||
      words.position?.start.offset !== place ||
      next.padding === "" ||
      place + next.token.length + next.padding.length !== next.end
    ) {
      return undefined;
    }
    // The probe goes in after the place, so the offsets up to it are the same in both sources.
    const probed = fromMarkdown(withProbes(text, [probeAfter(next)]).source).children;
    located = caretLineItem(text, start, place, candidate, probed);
    if (
      located === undefined ||
      !opensSublist(located, place) ||
      located.found.parent === undefined
    ) {
      return undefined;
    }
  }
  const inner = innerMarker(text, start, place, located.found.quotes);
  return inner === undefined ? undefined : { inner, place, start };
}

/** What typing `data` at `caret` writes where the caret stands at the start of the words of an
 *  item whose content opens, on its own marker line, with the marker of the first item of its
 *  sublist, as after the first `- ` of `- - Bravo`. A caret before those words on their line, at
 *  its start or in its indent, quote prefix, marker or padding, stands at their start too, as the
 *  list keys read it (`itemPlace`): the Proof editor has no place before them. The Proof editor's
 *  item holds an empty paragraph before that sublist, and the words typed there go into it. So
 *  the box writes the words of `data` at the start of the item's words, keeping what stands
 *  before them on the line, and moves the inner marker to a line of its own, inside the line's
 *  quotes and at the column it stood at, the item's content column, so the sublist stays where it
 *  was (`innerLead`). Where the inner item cannot start right after the typed words' line
 *  (`interruptsParagraph`), a blank line, inside the quotes, goes between them, as the editor
 *  writes one, so it stays an item. Each line of the words after their first goes in at the inner
 *  marker's column too, inside the line's quotes, and an empty one as the quotes alone, so every
 *  line of the words stays in the outer item and the inner item stays under it. The edit replaces
 *  nothing, so its undo gives back the text as it was. The caret ends after the words.
 *
 *  An empty inner item, its marker and a blank with nothing after them, cannot interrupt a
 *  paragraph, and CommonMark reads it as the outer item's words where the outer item's line
 *  continues a paragraph, as in `- Alpha\n  - - ` that Tab leaves of `- Alpha\n- - `, where the
 *  editor's item still holds the empty paragraph and the sublist. Where the outer item's first
 *  paragraph starts with that marker, the line is read again with words put after the marker
 *  (`probeAfter`), as the list keys read a bare marker, and the sublist kept only where the
 *  outer item stands in another item. A line CommonMark reads as no item, such as a rule, stays
 *  as it is, and a dash with no blank after it stays words: it is also how a dash typed as a
 *  word reads (`sublistOpening`).
 *
 *  Markdown holds no blanks at the start of an item's words: blanks after its marker widen the
 *  marker's padding, and five of them make the words code, and blanks before the marker move it;
 *  either way the item's columns change, and with them the items the line and the lines under it
 *  stand in. Nor can an item's words start with an empty line. The Proof editor reads a paste as
 *  Markdown, which drops both. So the empty lines that start `data`, the blanks on them and the
 *  blanks that start its words go, and the words start on the marker line. Blanks alone, typed
 *  or put in there, add nothing: their edit puts nothing in and leaves the caret where it was.
 *
 *  Undefined anywhere else, where the typing is the browser's own, and for `data` of line breaks
 *  with no words, or of nothing. */
export function listTypingEdit(text: string, caret: number, data: string): NewlineEdit | undefined {
  const wordsStart = data.search(/[^ \t\r\n]/);
  if (wordsStart === -1 && !/^[ \t]+$/.test(data)) return undefined;
  const opening = sublistOpening(text, caret);
  if (opening === undefined) return undefined;
  if (wordsStart === -1) return { caret, end: caret, start: caret, text: "" };
  const { inner, place, start } = opening;
  const lead = innerLead(text, start, inner);
  const blankLine = quotedBlankLine(text, start, inner);
  const [first, ...later] = data.slice(wordsStart).split(/\r\n?|\n/);
  const words = later.reduce(
    (lines, line) => `${lines}\n${line === "" ? blankLine.slice(0, -1) : lead + line}`,
    first
  );
  const blank = interruptsParagraph(inner) ? "" : blankLine;
  return {
    caret: place + words.length,
    end: place,
    start: place,
    text: `${words}\n${blank}${lead}`,
  };
}

/** Whether a box takes no typing now: disabled, read only, or inside a part marked disabled, as a
 *  held box is. */
function takesNoTyping(field: HTMLTextAreaElement): boolean {
  return field.disabled || field.readOnly || field.closest('[aria-disabled="true"]') !== null;
}

/** Whether the list keys and list typing leave an event alone: a press or an input another
 *  handler took, one of an input method's composition, and any in a box that takes no typing now
 *  (`takesNoTyping`). */
function leftAlone(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement> | InputEvent,
  field: HTMLTextAreaElement
): boolean {
  return (
    event.defaultPrevented ||
    ("inputType" in event ? event.isComposing : inputMethodKey(event)) ||
    takesNoTyping(field)
  );
}

/** Whether a list edit's own native command runs now. The browser fires `beforeinput` for that
 *  command too, as `insertText`, and that input is the edit's, never typing to take
 *  (`listenListTyping`). */
let listCommandRuns = false;

/** Whether a list edit's own native command runs now, for a host that records each edit's input
 *  type: the command can stand in for a paste or a drop, whose type the host keeps. */
export function listEditRuns(): boolean {
  return listCommandRuns;
}

/** Runs the native `command` on the box's selection, `insertText` with `text` or `delete`, as one
 *  edit whose undo the browser keeps, and returns whether the browser made it. */
function listCommand(
  field: HTMLTextAreaElement,
  command: "delete" | "insertText",
  text?: string
): boolean {
  listCommandRuns = true;
  try {
    return field.ownerDocument.execCommand(command, false, text);
  } finally {
    listCommandRuns = false;
  }
}

/** Whether the browser would truncate the whole edit at the box's `maxLength`. */
function exceedsMaxLength(field: HTMLTextAreaElement, edit: SourceEdit): boolean {
  const maxLength = field.maxLength;
  return (
    maxLength >= 0 && field.value.length - (edit.end - edit.start) + edit.text.length > maxLength
  );
}

/** Makes a list edit of the box's text, `text` for `start`..`end`, as one native command, whose
 *  undo the browser keeps: insertText, or delete where `text` is empty. The caret then goes to
 *  `caret`; where the browser refuses the command the selection goes back where it was. Returns
 *  whether the browser made it. An edit that changes nothing, as for blanks typed alone
 *  (`listTypingEdit`), makes no command, so it adds no undo step, and leaves the caret where it
 *  was: it counts as made. */
function makeListEdit(field: HTMLTextAreaElement, edit: NewlineEdit): boolean {
  if (edit.start === edit.end && edit.text === "") return true;
  const { selectionStart, selectionEnd } = field;
  // A collapsed insertText joins the typing before it into one undo step. Selecting, the caret
  // alone included, closes that typing first, so undo restores the words typed before the edit.
  field.setSelectionRange(edit.start, edit.end);
  const made =
    edit.text === "" ? listCommand(field, "delete") : listCommand(field, "insertText", edit.text);
  if (!made) {
    field.setSelectionRange(selectionStart, selectionEnd);
    return false;
  }
  // The browser leaves the caret after the inserted text, which can reach past the new item's
  // marker line or past the inner marker's indent. Placing the caret where the edit says also
  // closes the command's undo step, so the characters typed next are a step of their own.
  field.setSelectionRange(edit.caret, edit.caret);
  return true;
}

/** Runs after reference-picker keys. Tab and Shift+Tab move the caret's list item, or every item
 *  a selection touches (`listSelectionTabEdit`). The browser owns both the edit and its undo
 *  history. The caret, and each end of a selection, stay where the person put them, moved only
 *  with the text the key changes, but for one before an item's words on its marker line, which
 *  goes where the Proof editor's caret would stand (`listTabEdit`, `listSelectionTabEdit`), also
 *  when the key moves nothing. */
export function textareaListKey(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement>,
  field: HTMLTextAreaElement
): boolean {
  const tab = event.key === "Tab" && !event.ctrlKey && !event.metaKey && !event.altKey;
  const exit = armsListTabExit(event);
  if ((!tab && !exit) || leftAlone(event, field)) return false;
  if (exit) {
    armListTabExit(field);
    event.preventDefault();
    event.stopPropagation();
    return true;
  }
  if (isListTabExit("nativeEvent" in event ? event.nativeEvent : event)) return false;
  const edit = listSelectionTabEdit(
    field.value,
    field.selectionStart,
    field.selectionEnd,
    event.shiftKey
  );
  if (edit === undefined) return false;
  const { selectionStart, selectionEnd, selectionDirection, scrollTop } = field;
  if (changesNothing(edit)) {
    // No command, so no undo step: the caret alone moves.
    const [from, to] = [edit.map(selectionStart), edit.map(selectionEnd)];
    if (from !== selectionStart || to !== selectionEnd) {
      field.setSelectionRange(from, to, selectionDirection);
    }
    event.preventDefault();
    event.stopPropagation();
    return true;
  }
  // Native insertText can truncate a replacement at maxLength, so refuse the whole edit.
  const maxLength = field.maxLength;
  if (
    maxLength >= 0 &&
    field.value.length - (edit.end - edit.start) + edit.replacement.length > maxLength
  ) {
    event.preventDefault();
    event.stopPropagation();
    return true;
  }
  // Selecting a range separates consecutive native commands into individual undo steps.
  field.setSelectionRange(edit.start, edit.end);
  const inserted = listCommand(field, "insertText", edit.replacement);
  if (inserted) {
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd), selectionDirection);
    moveTheBox(field, scrollTop - field.scrollTop);
    event.preventDefault();
    event.stopPropagation();
  } else {
    field.setSelectionRange(selectionStart, selectionEnd, selectionDirection);
  }
  return inserted;
}

/** The key that adds a line in a box: Enter, or Shift+Enter where the box sends on Enter. */
export type NewlineKey = "Enter" | "Shift+Enter";

/** The box's newline key in a list (`listNewlineEdit`). The host names its newline key and calls
 *  this once its own send keys and the reference picker have passed the press. Any other Enter,
 *  Shift+Enter in a box whose newline key is Enter included, keeps its own meaning. The browser
 *  owns both the edit and its undo history: the key's whole edit is one native command, so one
 *  undo takes back the one key. The caret then goes where the edit puts it. */
export function textareaListNewline(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement>,
  field: HTMLTextAreaElement,
  newlineKey: NewlineKey
): boolean {
  if (event.key !== "Enter" || event.ctrlKey || event.metaKey || event.altKey) return false;
  if (event.shiftKey !== (newlineKey === "Shift+Enter")) return false;
  const { selectionStart, selectionEnd } = field;
  if (leftAlone(event, field) || selectionStart !== selectionEnd) return false;
  const edit = listNewlineEdit(field.value, selectionStart);
  if (edit === undefined) return false;
  // Native insertText can truncate the new item at maxLength. The browser's own newline then
  // adds what still fits, as it does outside a list.
  if (exceedsMaxLength(field, edit) || !makeListEdit(field, edit)) return false;
  event.preventDefault();
  event.stopPropagation();
  return true;
}

/** The inputs that put given words in place of a collapsed selection, as typing does: a typed
 *  character or word, a paste and a yank. Each can be cancelled, so the box makes the list's edit
 *  in its place. A replacement (`insertReplacementText`) puts its words in place of other words
 *  than the selection, and an input method's inputs cannot be cancelled, so neither is here: a
 *  composition's words are read once it ends. Nor is a drop: where the selection stands at a
 *  drop's `beforeinput` differs between engines, so its words are read once the browser has
 *  dropped them (`droppedAt`). */
const WORDS_INPUTS: ReadonlySet<string> = new Set([
  "insertText",
  "insertFromPaste",
  "insertFromPasteAsQuotation",
  "insertFromYank",
]);

/** The words an input puts in: its `data`, as the Input Events spec gives a textarea's paste and
 *  drop, or, as a fallback for an engine that gives none, the plain text of its `dataTransfer`. */
function inputWords(event: InputEvent): string | undefined {
  return event.data || event.dataTransfer?.getData("text/plain");
}

/** Words a cancelable input puts in at the caret (`WORDS_INPUTS`): where `listTypingEdit` has an
 *  edit for them there, the box makes it (`makeListEdit`) in place of the browser's own input. An
 *  edit that adds nothing, as for blanks alone, makes no command, so it adds no undo step, and
 *  the input is cancelled with the text and the caret as they were. Any other input is the
 *  browser's: an input of another kind, of a composition or over a selection, the input of a list
 *  edit's own command (`listCommand`), any input in a box that takes no typing now, and one past
 *  the box's `maxLength`, which the browser's own input cuts to what fits. */
function typeWords(event: InputEvent, field: HTMLTextAreaElement): void {
  if (listCommandRuns || !WORDS_INPUTS.has(event.inputType)) return;
  const { selectionStart, selectionEnd } = field;
  if (selectionStart !== selectionEnd || leftAlone(event, field)) return;
  const data = inputWords(event);
  if (data === undefined) return;
  const edit = listTypingEdit(field.value, selectionStart, data);
  if (edit === undefined || exceedsMaxLength(field, edit)) return;
  if (!makeListEdit(field, edit)) return;
  event.preventDefault();
  event.stopPropagation();
}

/** The edit that turns `from` into `to`: `to`'s text for the one range of `from` in which they
 *  differ (`diffRange`). */
function differingRange(from: string, to: string): SourceEdit {
  const { end, start } = diffRange(from, to);
  return { end, start, text: to.slice(start, end + to.length - from.length) };
}

/** Where the browser put the dropped words `data` into `before`, the box's text as the drop found
 *  it: the place at which the box now holds `before` with `data` put in there. The text alone
 *  decides where it allows one such place. Where it allows more, as beside words like the dropped
 *  ones, the selection the browser left over the dropped words, or a caret right after them,
 *  decides among them. Undefined where neither finds a place, as where the browser changed the
 *  words or cut them at the box's `maxLength`. */
function droppedAt(field: HTMLTextAreaElement, before: string, data: string): number | undefined {
  const { selectionEnd, selectionStart, value } = field;
  if (value.length !== before.length + data.length) return undefined;
  // A place keeps the text before it and after it: it is no later than the start both texts
  // share, and no earlier than the end they share.
  const { start } = diffRange(before, value);
  let shared = 0;
  while (shared < before.length && before.at(-1 - shared) === value.at(-1 - shared)) shared++;
  const places: number[] = [];
  for (let at = before.length - shared; at <= start; at++) {
    if (value.startsWith(data, at)) places.push(at);
  }
  if (places.length === 1) return places[0];
  const selected =
    selectionEnd - selectionStart === data.length
      ? selectionStart
      : selectionStart === selectionEnd
        ? selectionEnd - data.length
        : undefined;
  return selected !== undefined && places.includes(selected) ? selected : undefined;
}

/** The words `data` the browser has already written into the box at `at` of `before`, the box's
 *  text before them, as a composition's end and a drop find them. Where the box holds `before`
 *  with `data` at `at`, and `listTypingEdit` has an edit for `data` there, the box changes what
 *  differs between its text and that edit's text (`makeListEdit`), and the caret goes where the
 *  edit puts it: after the words, or back at `at` for blanks alone, which the change takes out
 *  again. The browser has already made its own undo step for the words, so this is a second one,
 *  after it. Anything else stays as the browser wrote it: words with no edit, empty ones among
 *  them, a box that takes no typing now, a text in another shape, and an edit past the box's
 *  `maxLength`. */
function listWrittenWords(
  field: HTMLTextAreaElement,
  before: string,
  at: number,
  data: string
): void {
  if (takesNoTyping(field)) return;
  const edit = listTypingEdit(before, at, data);
  if (edit === undefined) return;
  const written = before.slice(0, at) + data + before.slice(at);
  if (field.value !== written) return;
  const listed = before.slice(0, edit.start) + edit.text + before.slice(edit.end);
  const change = { ...differingRange(written, listed), caret: edit.caret };
  if (!exceedsMaxLength(field, change)) makeListEdit(field, change);
}

/** Puts list typing (`listTypingEdit`) on the box, for every way words go in at its caret, so
 *  that a line of two markers reads as the Proof editor holds it however they came. A cancelable
 *  input's words (`typeWords`) come from the box's native `beforeinput`, since React's
 *  `onBeforeInput` is the `textInput` event, which carries no input type. The words of a
 *  composition and of a drop are read once the browser has written them (`listWrittenWords`): a
 *  composition's at its end, against the text and collapsed caret it started from, and a drop's
 *  at its `input`, against the text its `beforeinput` found, after any deletion of a move, and the
 *  place the browser put them (`droppedAt`). A composition that starts over a selection is left
 *  to the browser, and so is a composition or a drop the box loses the focus during, or a drop
 *  another input comes between. Returns the step that takes the listeners off. */
export function listenListTyping(field: HTMLTextAreaElement): () => void {
  let composing: { readonly caret: number; readonly value: string } | undefined;
  let dropping: { readonly data: string; readonly value: string } | undefined;
  const listening = new AbortController();
  const { signal } = listening;
  field.addEventListener(
    "beforeinput",
    (event) => {
      dropping = undefined;
      if (event.inputType === "insertFromDrop") {
        const data = inputWords(event);
        if (data && !leftAlone(event, field)) dropping = { data, value: field.value };
      } else typeWords(event, field);
    },
    { signal }
  );
  field.addEventListener(
    "input",
    (event) => {
      const drop = dropping;
      dropping = undefined;
      if (drop === undefined || !(event instanceof InputEvent)) return;
      if (event.inputType !== "insertFromDrop") return;
      const at = droppedAt(field, drop.value, drop.data);
      if (at !== undefined) listWrittenWords(field, drop.value, at, drop.data);
    },
    { signal }
  );
  field.addEventListener(
    "compositionstart",
    () => {
      const { selectionEnd, selectionStart, value } = field;
      composing = selectionStart === selectionEnd ? { caret: selectionStart, value } : undefined;
    },
    { signal }
  );
  field.addEventListener(
    "compositionend",
    (event) => {
      const before = composing;
      composing = undefined;
      if (before !== undefined) listWrittenWords(field, before.value, before.caret, event.data);
    },
    { signal }
  );
  field.addEventListener(
    "blur",
    () => {
      composing = undefined;
      dropping = undefined;
    },
    { signal }
  );
  return () => listening.abort();
}
