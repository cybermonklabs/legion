import { type MovedBlock, readsBack } from "./textarea-list-readback";
import {
  type Block,
  blankStart,
  blockEnd,
  columns,
  contentIndent,
  endingParagraph,
  fits,
  followsParagraph,
  holdsBoxOrNothing,
  type Indentation,
  type Item,
  indentation,
  interruptsParagraph,
  type List,
  type ListMarker,
  type Located,
  lineContinuesParagraph,
  lineEndAt,
  lineParagraph,
  lineStart,
  marker,
  markerLine,
  markerWidth,
  openingWords,
  quotedBlankLine,
  type SourceEdit,
  selectionMarker,
  verbatimColumn,
} from "./textarea-list-source";

/**
 * The item moves both keys plan with: the re-indent of an item's lines (`shiftLine`, `shiftLines`,
 * `moveItem`), how an item put right under a paragraph line is written there (`itemOpening`), the
 * blank lines that go where a key puts more into an empty item (`blanksAfterEmptyItem`), Tab and
 * Shift+Tab on one item (`itemTabEdit`), the lift of items out of their list (`liftItems`), and
 * the one edit that makes many source changes (`joinEdits`). A key changes only the lines of the
 * items and blocks it moves; the read-back of `textarea-list-readback.ts` holds back a plan that
 * would read another block otherwise. Tab and Shift+Tab over a caret or a selection plan with them
 * in `textarea-list-tab.ts`, and the newline key in `textarea-list-newline.ts`. Reading the source
 * they change is `textarea-list-source.ts`'s.
 */

/** A list key's edit of a box's text: `replacement` for `start`..`end`, and where an offset of the
 *  old text stands in the new one. */
export interface ListTabEdit {
  readonly start: number;
  readonly end: number;
  readonly replacement: string;
  readonly map: (position: number) => number;
}

/** Whether `edit` leaves the text as it was: it puts nothing in place of nothing. */
export function changesNothing(edit: ListTabEdit): boolean {
  return edit.start === edit.end && edit.replacement === "";
}

/** Moves `line`, which starts at `at` and whose quotes and indent `indent` reads (`indentation`),
 *  by `shift` columns, adding the change to `edits`: the columns of its indent up to `column`,
 *  counted from where the quotes end, or all of them where the indent is shorter, are written
 *  again as spaces at their new width, no further left than its quotes, and every byte past them
 *  stays as written. A line of code or of an HTML block whose leading spaces and tabs are the
 *  block's content passes the column past which the block's lines are content (`verbatimColumn`).
 *  A tab past that column stays a tab, and a tab that the column cuts through keeps only its
 *  columns past it, as spaces, as CommonMark reads the block's content there. Any other line
 *  passes its whole indent (`indent.indent`), since CommonMark reads only the columns of its
 *  leading spaces and tabs: they are all written as spaces at its old column plus `shift`, where a
 *  tab kept there could reach another tab stop and change the block the line reads as. */
export function shiftLine(
  line: string,
  indent: Indentation,
  at: number,
  shift: number,
  column: number,
  edits: SourceEdit[]
): void {
  // The columns the move writes again, and where they end in the line: at `end`, and
  // `width - structural` columns past them where they end inside a tab.
  const structural = Math.min(column, indent.indent);
  let end = indent.prefixEnd;
  let width = 0;
  while (width < structural) {
    width += line[end] === "\t" ? 4 - ((indent.baseColumn + width) % 4) : 1;
    end++;
  }
  const next = Math.max(0, structural + shift);
  const extra = indent.needsQuoteSpace && next > 0 ? 1 : 0;
  const spaces = " ".repeat(next + extra + width - structural);
  if (line.slice(indent.prefixEnd, end) !== spaces) {
    edits.push({ end: at + end, start: at + indent.prefixEnd, text: spaces });
  }
}

type Holder = (start: number) => { readonly at: number; readonly column: number };

/** Parsed containers distinguish prefixes from marker-like code, HTML and paragraph text. */
function linePath(text: string, blocks: readonly Block[], start: number, end: number) {
  const containers: Block[] = [];
  let nodes = blocks;
  for (;;) {
    const node = nodes.find((block) => {
      const from = block.position?.start.offset;
      const to = blockEnd(text, block);
      return from !== undefined && to !== undefined && from <= end && to >= start;
    });
    if (node === undefined) return { containers, leaf: undefined };
    if (node.type === "list") {
      nodes = node.children;
    } else if (node.type === "listItem" || node.type === "blockquote") {
      containers.push(node);
      nodes = node.children;
    } else {
      return { containers, leaf: node };
    }
  }
}

/** A tab after `>` gives one column to the quote and the rest to its content.
 *  An item's continuation lines retain its marker line's offset inside its enclosing container,
 *  even where that container is a quote whose prefix has another width on this line. */
function lineContainers(
  text: string,
  start: number,
  containers: readonly Block[],
  holder: Holder
): { readonly contents: readonly number[]; readonly at: number } | undefined {
  const contents: number[] = [];
  let { at, column } = holder(start);
  for (const [index, node] of containers.entries()) {
    const from = node.position?.start.offset;
    if (from === undefined) return undefined;
    if (node.type === "blockquote") {
      while (text[at] === " " || text[at] === "\t") at++;
      if (text[at] !== ">") return undefined;
      at++;
      column = columns(text.slice(start, at)) + (text[at] === " " || text[at] === "\t" ? 1 : 0);
    } else if (from >= start) {
      const own = markerLine(text, from, 0);
      if (own === undefined) return undefined;
      const after = columns(text.slice(start, from)) + own.token.length;
      const padding = columns(own.padding, after) - after;
      at = from + own.token.length;
      column = after + (blankStart(own) || padding > 4 ? 1 : padding);
    } else {
      const markerLineStart = lineStart(text, from);
      const opened = lineContainers(text, markerLineStart, containers.slice(0, index + 1), holder);
      if (opened === undefined) return undefined;
      const outer = index === 0 ? holder(markerLineStart).column : opened.contents[index - 1];
      column += opened.contents[index] - outer;
    }
    contents.push(column);
  }
  return { at, contents };
}

/** Tabs in a moved container prefix must keep their old columns, or its block content can move
 *  against its markers. Code and HTML own every byte past their structural content boundary,
 *  including on later and blank lines. Only a tab cut by that boundary loses its byte spelling:
 *  its remaining columns become spaces too. Empty containers outside code and HTML keep their
 *  trailing whitespace; task-box separators are beyond the prefix and stay literal. */
export function containerEdit(
  text: string,
  start: number,
  from: number,
  blocks: readonly Block[],
  quotes: number,
  column: number
): SourceEdit | undefined {
  const end = lineEndAt(text, start);
  let first = from;
  while (first < end && text[first] !== "\t") first++;
  if (first === end) return undefined;
  const { containers, leaf } = linePath(text, blocks, start, end);
  const opens = containers.some(
    (node) => node.type === "blockquote" || (node.position?.start.offset ?? -1) >= start
  );
  if (!opens) return undefined;
  const holder: Holder = (line) => {
    const indent = indentation(text.slice(line, lineEndAt(text, line)), quotes);
    return { at: line + indent.prefixEnd, column: indent.baseColumn + column };
  };
  const read = lineContainers(text, start, containers, holder);
  if (read === undefined) return undefined;
  let words = read.at;
  while (text[words] === " " || text[words] === "\t") words++;
  let boundary = leaf === undefined ? undefined : columns(text.slice(start, words));
  const content = read.contents[read.contents.length - 1];
  const leafStart = leaf?.position?.start.offset;
  if (boundary !== undefined && leaf?.type === "code" && leafStart !== undefined) {
    const opening = /`{3,}|~{3,}/y;
    opening.lastIndex = leafStart;
    const fence = opening.exec(text)?.[0];
    const closing = text.slice(words, end).replace(/[ \t]+$/, "");
    const closes =
      fence !== undefined &&
      start === lineStart(text, blockEnd(text, leaf) ?? end) &&
      boundary < content + 4 &&
      closing.length >= fence.length &&
      closing === fence[0].repeat(closing.length);
    if (fence === undefined) {
      boundary = Math.min(boundary, content + 4);
    } else if (leafStart < start && !closes) {
      const fenceLine = lineStart(text, leafStart);
      const opened = lineContainers(text, fenceLine, containers, holder);
      if (opened === undefined) return undefined;
      const indent =
        columns(text.slice(fenceLine, leafStart)) - opened.contents[opened.contents.length - 1];
      boundary = Math.min(boundary, content + indent);
    }
  } else if (boundary !== undefined && leaf?.type === "html" && (leafStart ?? end) < start) {
    boundary = Math.min(boundary, content);
  }
  let at = from;
  let width = columns(text.slice(start, from));
  let written = "";
  let tab = false;
  while (boundary === undefined ? at < read.at : width < boundary) {
    if (text[at] === "\t") {
      written += " ".repeat(4 - (width % 4));
      width += 4 - (width % 4);
      tab = true;
    } else {
      written += text[at];
      width++;
    }
    at++;
  }
  return tab ? { end: at, start: from, text: written } : undefined;
}

/** The padding after the marker `head` reads once `edit`, its `containerEdit` from the marker's
 *  end, is made. */
export function movedPadding(text: string, head: ListMarker, edit: SourceEdit | undefined): string {
  if (edit === undefined) return head.padding;
  return /^[ \t]*/.exec(`${edit.text}${text.slice(edit.end, head.end)}`)?.[0] ?? "";
}

/** Moves each line of `text` from `start` to `end`, inside `quotes` quotes, by `shift` columns,
 *  adding the changes to `edits` (`shiftLine`): each line with words, and each line of only spaces
 *  or tabs inside code or an HTML block that CommonMark keeps as written. A line whose leading
 *  spaces and tabs are content of such a block keeps every byte past that block's column
 *  (`verbatimColumn` of `blocks`, the blocks the lines stand in, in an item whose content starts
 *  at `column`); any other line's whole indent moves. An empty line, and a line of only spaces or
 *  tabs anywhere else, is a blank line and stays as it is. */
export function shiftLines(
  text: string,
  start: number,
  end: number,
  shift: number,
  column: number,
  quotes: number,
  edits: SourceEdit[],
  blocks: readonly Block[]
): void {
  if (shift === 0) return;
  const verbatim = verbatimColumn(text, blocks, column, quotes);
  let lineStart = start;
  for (const source of text.slice(start, end).split("\n")) {
    const at = lineStart;
    lineStart += source.length + 1;
    const indent = indentation(source, quotes);
    // A CR can end a source line; Unicode spaces on that line are content, not Markdown blanks.
    const blank = /^[ \t]*\r?$/.test(source.slice(indent.indentEnd));
    if (blank && indent.indentEnd === indent.prefixEnd) continue;
    const boundary = verbatim(at, indent.indentEnd);
    if (blank && boundary === undefined) continue;
    shiftLine(source, indent, at, shift, boundary ?? indent.indent, edits);
    const containers =
      boundary === undefined
        ? containerEdit(text, at, at + indent.indentEnd, blocks, quotes, column)
        : undefined;
    if (containers !== undefined) edits.push(containers);
  }
}

/** How an item that Tab or Shift+Tab puts right under a paragraph line is written there, where its
 *  marker line holds nothing but its marker and a task's box (`itemOpening`): `join` puts the
 *  item's first block's first line on the marker line with `edits`, the last of which ends right
 *  before that line's words or inner marker, and `blank` keeps the marker line and puts a blank
 *  line before it. */
export type Opening =
  | { readonly kind: "join"; readonly edits: readonly SourceEdit[] }
  | { readonly kind: "blank" };

/** What the marker line of `item`, whose marker `head` reads, holds once its first block goes on
 *  it (`itemOpening`): the edits that put that block's first line there, after the marker or the
 *  box and one space, or `words` where the line already holds the item's words, `empty` where the
 *  item holds nothing more, and `blank` where the block cannot go there. A list goes there where it
 *  can interrupt a paragraph, a bullet list or one numbered from 1, and its first item's line then
 *  holds words, its own or those its first block puts there in turn; its marker keeps its column
 *  past the item's content column. Over another block, a box alone is the words CommonMark reads. */
function markerLineOpening(
  text: string,
  item: Item,
  head: ListMarker,
  quotes: number
): readonly SourceEdit[] | "words" | "empty" | "blank" {
  if (!holdsBoxOrNothing(text, head)) return "words";
  const words = head.at + head.token.length + head.padding.length;
  const opening = openingWords(text, item, head);
  // The marker's padding, or the blanks after a box, become one space, and the line break and
  // the next line's quotes and indent go.
  const put = (padding: number, end: number, blanks = " "): SourceEdit[] => [
    { end: head.end, start: padding, text: blanks },
    { end, start: head.end, text: "" },
  ];
  if (words < head.end) return opening === undefined ? "words" : put(words + "[ ]".length, opening);
  const markerEnd = head.at + head.token.length;
  if (opening !== undefined) return put(markerEnd, opening);
  const first = item.children[0];
  const start = first?.position?.start.offset;
  if (start === undefined || start <= head.end) return "empty";
  if (first.type !== "list") return "blank";
  const inner = first.children[0];
  const innerHead = inner === undefined ? undefined : marker(text, inner, quotes);
  if (innerHead === undefined || !/^(?:[-+*]|1[.)])$/.test(innerHead.token)) return "blank";
  const rest = markerLineOpening(text, inner, innerHead, quotes);
  if (rest === "empty" || rest === "blank") return "blank";
  const past = Math.max(0, innerHead.indent - contentIndent(head));
  const own = put(markerEnd, innerHead.at, " ".repeat(1 + past));
  return rest === "words" ? own : [...own, ...rest];
}

/** How the item whose marker `head` reads is written where its line opens right after a paragraph
 *  that ends at `paragraphEnd` (`followsParagraph`), as the Proof editor writes it there, where its
 *  marker line holds nothing but its marker and a task's box: such a marker cannot open an item
 *  after a paragraph line, since CommonMark reads it as more of the paragraph's words, or `-` as a
 *  setext underline that makes them a heading. Where the item opens with a paragraph on the next
 *  line, or with a list that can go on the marker line, `join` puts that block's first line there
 *  (`- more`, `- [ ] more`, `- - kid`): the line break and the next line's indent go, and its
 *  first edit ends at the marker line's end, which then stands right before the words or the
 *  inner marker. Before any other block, as code, a quote or a heading, `blank` puts a blank line
 *  before the marker line, as the editor writes code and a quote there: on the marker line, a
 *  heading would leave no place for the words a person types into the item's empty first
 *  paragraph, which the editor holds before the heading, and the editor writes it there only while
 *  that paragraph is empty. Undefined where the line opens right after no paragraph, where the
 *  item holds nothing more, which Tab leaves with no blank line before it, as the box writes such
 *  an empty item, for a box alone over another block, which CommonMark reads as words, and for a
 *  marker after another on its line. */
export function itemOpening(
  text: string,
  item: Item,
  head: ListMarker,
  paragraphEnd: number | undefined,
  quotes: number
): Opening | undefined {
  if (head.split !== undefined || !followsParagraph(text, head, paragraphEnd)) return undefined;
  const line = markerLineOpening(text, item, head, quotes);
  if (line === "words" || line === "empty") return undefined;
  if (line === "blank") return { kind: "blank" };
  return { edits: line, kind: "join" };
}

/** Re-indents the source lines of `item`, whose marker `head` reads: its marker line by `by`, with
 *  `token` as its marker, and each later line with words, or of code or of an HTML block kept as
 *  written, by as far as the item's content moves (`shiftLines`), a line of code or HTML keeping
 *  every byte past its block's column (`verbatimColumn`). The content starts one column past a
 *  marker that ends its line, however many blanks follow it, as CommonMark reads it
 *  (`contentIndent`). Where the item lands right under a paragraph line, `opening` writes its
 *  marker line as the Proof editor writes it there (`itemOpening`). Adds the changes to `edits`
 *  and returns where the item ends, at the end of the last line it holds (`blockEnd`), the column
 *  the item's content then starts at (`column`) and that column counted from where the line's
 *  quotes end (`content`). */
export function moveItem(
  text: string,
  item: Item,
  head: ListMarker,
  by: number,
  token: string,
  quotes: number,
  edits: SourceEdit[],
  opening?: Opening
): { readonly column: number; readonly content: number; readonly end: number } | undefined {
  const end = blockEnd(text, item);
  if (end === undefined) return undefined;
  const nextIndent = head.indent + by;
  const nextBase = head.baseColumn + (head.needsQuoteSpace && nextIndent > 0 ? 1 : 0);
  const moves =
    nextBase + nextIndent + token.length !== head.baseColumn + head.indent + head.token.length;
  const markerLineStart = lineStart(text, head.at);
  const markerEnd = head.at + head.token.length;
  // A moved marker's padding keeps its width (`containerEdit`), so its content moves as far.
  const padding = moves
    ? containerEdit(text, markerLineStart, markerEnd, [item], quotes, head.indent)
    : undefined;
  const nextWidth = markerWidth(token, movedPadding(text, head, padding), nextBase + nextIndent);
  const content = contentIndent(head, nextIndent, token, nextWidth);
  const oldContent = contentIndent(head);
  if (head.split !== undefined) {
    edits.push({
      end: head.at,
      start: head.split.start,
      text: `\n${head.split.prefix}${" ".repeat(nextIndent)}`,
    });
  } else {
    if (opening?.kind === "blank") {
      const blank = quotedBlankLine(text, markerLineStart, head);
      edits.push({ end: markerLineStart, start: markerLineStart, text: blank });
    }
    // The marker line's indent is no content of code or HTML: all of it moves (`shiftLine`).
    if (by !== 0) {
      const line = text.slice(markerLineStart, head.end);
      shiftLine(line, head, markerLineStart, by, head.indent, edits);
    }
  }
  if (token !== head.token) {
    edits.push({ end: markerEnd, start: head.at, text: token });
  }
  if (padding !== undefined) edits.push(padding);
  // The lines the opening puts on the marker line take no indent of their own: its last edit ends
  // right before the words or the inner marker it puts there.
  let rest = head.end;
  if (opening?.kind === "join") {
    edits.push(...opening.edits);
    const inner = opening.edits[opening.edits.length - 1].end;
    rest = lineEndAt(text, inner);
    const joined = containerEdit(
      text,
      lineStart(text, inner),
      inner,
      item.children,
      quotes,
      oldContent
    );
    if (joined !== undefined) edits.push(joined);
  }
  shiftLines(text, rest, end, content - oldContent, oldContent, quotes, edits, item.children);
  return { column: nextBase + content, content, end };
}

/** The edit that takes out the blank lines between the marker line of an empty item, whose marker
 *  `head` reads, and the line that starts at `next`, where a key puts what stands from that line
 *  on into that item: CommonMark ends an item that holds nothing at a blank line after its marker
 *  line, as an item may begin with one blank line only, so with those blank lines it would leave
 *  what the key put there out of the item, where the Proof editor stores it in the item. Tab puts
 *  an item into such an item (`itemTabEdit`, `sinkItem` in `textarea-list-tab.ts`), and Shift+Tab
 *  puts into an empty item it lifts the first later item of its list, or, where none follows it,
 *  the blocks after that list (`liftItems`). Undefined where no blank line comes between. */
export function blanksAfterEmptyItem(
  text: string,
  head: ListMarker,
  next: number
): SourceEdit | undefined {
  const lineBreak = text.indexOf("\n", head.end);
  return lineBreak !== -1 && lineBreak < next - 1
    ? { end: next - 1, start: lineBreak, text: "" }
    : undefined;
}

/** Whether a numbered item marked `token` that Tab puts in `other`'s sublist joins the numbered
 *  list `other` ends with. Where it does not, it opens a list, which can interrupt `other`'s
 *  paragraph only when it starts at 1. */
export function joinsList(text: string, other: Item, token: string, quotes: number): boolean {
  const nested = other.children.at(-1);
  const first = nested?.type === "list" ? nested.children[0] : undefined;
  return (
    nested?.type === "list" &&
    nested.ordered === true &&
    first !== undefined &&
    selectionMarker(text, first, quotes)?.token.at(-1) === token.at(-1)
  );
}

/** Shift+Tab on the items of `list` at the indexes `lifted`, in order: each moves out to the
 *  marker column of `parent`, the item the list stands in, and the items after it, up to the
 *  next one lifted, move with their subtrees to its content column, so they stay at their level
 *  as its children. Where the first of those items follows the paragraph the lifted item ends
 *  with and its marker line holds nothing but its marker and a task's box, it is written as the
 *  Proof editor writes it there (`itemOpening`): with its first block on its marker line, or with
 *  a blank line before it. Any other such first item whose line holds a marker that cannot
 *  interrupt a paragraph, its own with nothing after it, as an empty item's, or one after it on its
 *  line (`lineContinuesParagraph`), gets a blank line before it, so CommonMark keeps it as an item
 *  and its sublist as a list. Where the first lifted item's marker follows `parent`'s on their
 *  line, as Bravo's in `- - Bravo`, the lift leaves that line with `parent`'s marker last, after
 *  the markers before it, if any, and with nothing after it; where that line opens right after a
 *  paragraph, which ends at `parentParagraph` (`lineParagraph`), a blank line goes before it too.
 *  The blocks `after`, which follow the list in `parent`'s item, go in the last lifted item, where
 *  the Proof editor puts them: each of their lines moves as far as that item's content column
 *  then stands from `parent`'s, so they stand as far into it as they stood in `parent`'s item.
 *  Where they open with a list on the line right after the paragraph that item ends with, at the
 *  end of the list, and its first item cannot interrupt that paragraph, a blank line goes before
 *  it, so CommonMark keeps it a list. A lifted item that holds nothing, its marker on a line of its
 *  own or after `parent`'s, would end at a blank line after its marker line, empty, and leave what
 *  it takes in out of it: the first later item of its list, or, where it ends the list, the
 *  blocks. The blank lines between its marker line and those go (`blanksAfterEmptyItem`). A
 *  task's box alone on that line is words to CommonMark, so no blank line ends that item: the
 *  blank lines stay, and keep its empty first paragraph apart from what follows, as the Proof
 *  editor holds it. Adds the changes to `edits` and each block it moves to `moved`, with where it
 *  then stands (`readsBack`): each lifted item beside `parent`, each item after it in the last
 *  lifted item before that item, and each block of `after`, each item of a list among them, in the
 *  last lifted item. Returns where the last line it changes ends. */
export function liftItems(
  text: string,
  list: List,
  lifted: readonly number[],
  parent: ListMarker,
  parentParagraph: number | undefined,
  after: readonly Block[],
  quotes: number,
  edits: SourceEdit[],
  moved: MovedBlock[]
): number | undefined {
  let column = 0;
  // The column, after its quotes, where the content of the last lifted item then starts.
  let content = 0;
  let last = -1;
  let next = 0;
  let end: number | undefined;
  // The marker of the last lifted item.
  let liftedHead: ListMarker | undefined;
  for (let index = lifted[0]; index < list.children.length; index++) {
    const item = list.children[index];
    const head = selectionMarker(text, item, quotes);
    if (head === undefined) return undefined;
    const lifts = index === lifted[next];
    // Proof's lift wraps the remaining siblings in a new sublist under the lifted item.
    // Count that list from 1 so CommonMark does not read it as a lazy continuation.
    const token = last === -1 || !list.ordered ? head.token : `${index - last}${head.token.at(-1)}`;
    const indent = lifts
      ? parent.indent
      : column - head.baseColumn - (head.needsQuoteSpace ? 1 : 0);
    // The first adopted item comes right after the lifted item's last paragraph, where one ends
    // it. Where its marker line holds nothing but its marker and box, it goes on as the document
    // editor writes it there (`itemOpening`).
    const firstAdopted = !lifts && index === last + 1;
    const paragraphEnd = firstAdopted ? endingParagraph(list.children[last]) : undefined;
    const opening = itemOpening(text, item, head, paragraphEnd, quotes);
    // An item the lift leaves with a marker on its line that cannot interrupt the paragraph that
    // line comes right after gets a blank line before that line, as the document editor writes
    // it: the first adopted item, after the lifted item's last paragraph, and `parent`, whose line
    // the split from the lifted item's marker (`selectionMarker`) cuts back to its own marker,
    // which then has nothing after it, after the paragraph that line opens right after. An
    // existing blank line or another last block already keeps them apart.
    const emptied = lifts
      ? head.split !== undefined && followsParagraph(text, parent, parentParagraph)
      : opening === undefined && lineContinuesParagraph(text, head, paragraphEnd);
    if (emptied) {
      // A lifted item that shares `parent`'s line starts on that line too.
      const markerLineStart = head.at - head.indentEnd;
      edits.push({
        end: markerLineStart,
        start: markerLineStart,
        text: quotedBlankLine(text, markerLineStart, head),
      });
    }
    // A lifted item that holds nothing keeps the first item it takes in only with no blank line
    // between them.
    if (firstAdopted && liftedHead !== undefined && list.children[last].children.length === 0) {
      const blanks = blanksAfterEmptyItem(text, liftedHead, head.at - head.indentEnd);
      if (blanks !== undefined) edits.push(blanks);
    }
    const by = indent - head.indent;
    const placed = moveItem(text, item, head, by, token, quotes, edits, opening);
    if (placed === undefined) return undefined;
    if (lifts) {
      moved.push({ at: head.at, to: { item: parent.at, kind: "beside" } });
      column = placed.column;
      content = placed.content;
      last = index;
      next++;
      liftedHead = head;
    } else if (liftedHead !== undefined) {
      moved.push({ at: head.at, to: { item: liftedHead.at, kind: "into" } });
    }
    end = placed.end;
  }
  if (end === undefined || liftedHead === undefined) return undefined;
  const first = after[0]?.position?.start.offset;
  if (first === undefined) return end;
  for (const block of after) {
    for (const node of block.type === "list" ? block.children : [block]) {
      const at = node.position?.start.offset;
      if (at === undefined) return undefined;
      moved.push({ at, to: { item: liftedHead.at, kind: "into" } });
    }
  }
  const blocksEnd = blockEnd(text, after[after.length - 1]);
  if (blocksEnd === undefined) return undefined;
  const blocksStart = lineStart(text, first);
  const endsList = last === list.children.length - 1;
  // A list right after the paragraph the last lifted item ends with, where that item ends the
  // list, comes into that item, where a first item that cannot interrupt the paragraph, an empty
  // one or one numbered other than 1, would be more of the paragraph's words: a blank line goes
  // before it, as the document editor writes it.
  const paragraphEnd = endsList ? endingParagraph(list.children[last]) : undefined;
  const firstItem = after[0].type === "list" ? after[0].children[0] : undefined;
  const firstHead = firstItem === undefined ? undefined : selectionMarker(text, firstItem, quotes);
  const spaced =
    firstHead !== undefined &&
    followsParagraph(text, firstHead, paragraphEnd) &&
    (!interruptsParagraph(firstHead) || lineContinuesParagraph(text, firstHead, paragraphEnd));
  if (spaced) {
    const blank = quotedBlankLine(text, blocksStart, firstHead);
    edits.push({ end: blocksStart, start: blocksStart, text: blank });
  }
  // The blank lines after the last lifted item's marker line go where that item ends the list and
  // holds nothing.
  const blanks =
    endsList && list.children[last].children.length === 0
      ? blanksAfterEmptyItem(text, liftedHead, blocksStart)
      : undefined;
  if (blanks !== undefined) edits.push(blanks);
  const oldContent = contentIndent(parent);
  const shift = content - oldContent;
  shiftLines(text, blocksStart, blocksEnd, shift, oldContent, quotes, edits, after);
  if (shift !== 0) return blocksEnd;
  return spaced || blanks !== undefined ? blocksStart : end;
}

/** The edit that makes `edits`, in order of `start` and apart, to `text` from `start` to `end`. */
export function joinEdits(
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

/** The edit Tab, or Shift+Tab where `outdent`, makes for the item `found` whose own line starts at
 *  `start`. The item, and the item it moves by, can be one whose marker follows another's on its
 *  line (`selectionMarker`); Shift+Tab on such an item reads the paragraph, if any, that its line
 *  opens right after (`lineParagraph`), and takes the later items of its list, and the blocks
 *  after that list in its parent's item, into it (`liftItems`). Tab puts the item at the content
 *  column of the item before it (`contentIndent`), which, for an empty item with no task box, is
 *  one column past the marker: two columns under `-`, three under `1.`, however many spaces or
 *  tabs follow the marker. Tab puts an item that lands right under the paragraph the item before
 *  it ends with as the Proof editor writes it there (`itemOpening`). Where Tab puts the item into
 *  an empty item that holds nothing, after blank lines that end that item in CommonMark, those
 *  blank lines go, as the editor stores the item there (`blanksAfterEmptyItem`), also where the
 *  item already stands at that item's content column. No other line changes: where the text the
 *  key writes would read a block outside the items and blocks it moves otherwise, or would not
 *  read those at their new place with their words (`readsBack`), the key changes nothing, as on
 *  the first item of a list. The changes are made in order of where they start, as a lift can put
 *  a blank line before a line. */
export function itemTabEdit(
  text: string,
  start: number,
  found: Located,
  outdent: boolean
): ListTabEdit | undefined {
  const quotes = found.quotes;
  const current = selectionMarker(text, found.item, quotes);
  if (current === undefined) return undefined;
  const unchanged = { end: start, map: (position: number) => position, replacement: "", start };
  const otherItem = outdent ? found.parent : found.previous;
  if (otherItem === undefined) return unchanged;
  const other = selectionMarker(text, otherItem, quotes);
  if (other === undefined) return unchanged;
  const by = outdent ? other.indent - current.indent : contentIndent(other) - current.indent;
  // Tab into an empty item takes out the blank lines that end that item before `found.item`.
  const blanks =
    outdent || otherItem.children.length > 0 ? undefined : blanksAfterEmptyItem(text, other, start);
  if (by === 0 && blanks === undefined) return unchanged;

  const edits: SourceEdit[] = blanks === undefined ? [] : [blanks];
  const moved: MovedBlock[] = [];
  let end: number;
  if (outdent) {
    const index = found.list.children.indexOf(found.item);
    const blocks = otherItem.children;
    const after = blocks.slice(blocks.indexOf(found.list) + 1);
    const paragraph = lineParagraph(found);
    const lifted = liftItems(
      text,
      found.list,
      [index],
      other,
      paragraph,
      after,
      quotes,
      edits,
      moved
    );
    if (lifted === undefined) return undefined;
    end = lifted;
  } else {
    if (!fits(found.item, found.depth + 2)) return unchanged;
    const token =
      found.list.ordered && !joinsList(text, otherItem, current.token, quotes)
        ? `1${current.token.at(-1)}`
        : current.token;
    const opening = itemOpening(text, found.item, current, endingParagraph(otherItem), quotes);
    const placed = moveItem(text, found.item, current, by, token, quotes, edits, opening);
    if (placed === undefined) return undefined;
    moved.push({ at: current.at, to: { item: other.at, kind: "into" } });
    end = placed.end;
  }
  // A sort keeps the order of edits at one offset: an indent put in before the marker it moves.
  edits.sort((a, b) => a.start - b.start);
  if (edits.length === 0 || !readsBack(text, edits, moved)) return unchanged;
  // Blank lines taken out before the item's line start the edit there.
  return joinEdits(text, Math.min(start, edits[0].start), end, edits);
}
