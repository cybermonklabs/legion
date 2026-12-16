import { boxBlocks, micromarkBlocks, sourceLine } from "./textarea-list-box-reading";
import { newItemCodeSpan } from "./textarea-list-code-span";
import { editedText, placeAfter, type SourceEdit } from "./textarea-list-edits";
import { codeSpanAt } from "./textarea-list-inline";
import { lineColumn, markerAt, TASK_BOX_WIDTH, taskBoxAt } from "./textarea-list-marker";
import type { LineOpenings, SplitContext, SplitForm } from "./textarea-list-newline-split-context";
import { markerLineBox, opensItemContent } from "./textarea-list-place";
import {
  type Block,
  emptyItemChain,
  type Inline,
  type Item,
  lineEndAt,
  lineStart,
  markdownBlocks,
} from "./textarea-list-reading";
import { holdsBlocks, inParagraph } from "./textarea-list-tree";

/**
 * Where the newline key puts a backslash, or another escape, at the start of a line of the item it
 * writes, so that GFM reads as words what were words before the key: one pass over the line
 * openings of the written item (`escapeLineOpenings`), with the rule of each.
 */

/** The characters that can open block syntax at the start of a line's words: a list marker or a
 *  number, a heading, a heading's underline, a thematic break, a quote, a code fence, an HTML
 *  block, a table's row, a directive or a reference definition. */
const BLOCK_OPENER = /^[-+*#=_>`~<|:[\d]/;

/** The digits of a number before its `.` or `)`: a backslash that keeps the number words goes
 *  after them, before that punctuation. */
const NUMBER_DIGITS = /^\d+(?=[.)])/;

/** Whether `line`, whose words start at `column` of their line, opens with a task's box GFM reads
 *  there (`taskBoxAt`), then a blank or the line's end. */
function opensWithBox(line: string, column: number): boolean {
  return taskBoxAt(line, 0, "gfm", column) && /^(?:[ \t]|$)/.test(line.slice(TASK_BOX_WIDTH));
}

/** The kinds of `blocks` in document order, through each block that holds blocks (`holdsBlocks`). */
function blockKinds(blocks: readonly Block[]): string {
  const kinds: string[] = [];
  const walk = (nodes: readonly Block[]) => {
    for (const node of nodes) {
      kinds.push(node.type);
      if (holdsBlocks(node)) walk(node.children);
    }
  };
  walk(blocks);
  return kinds.join(" ");
}

/** Where a backslash goes in `words`, the words the newline key puts first in a new item's
 *  content, from there to their line's end, so that GFM reads them as the item's words, as the
 *  Proof editor's Markdown writer escapes the start of a paragraph's line
 *  (`packages/envoy/internal/dispatch/pmdoc/escape.go`). It goes before a bullet, a run of one to
 *  six `#`, or the `.` or `)` after a number, each followed by a space, a tab or the line's end,
 *  which open a list or a heading there, and before a `>`, which opens a quote
 *  (`needsInlineEscape`). It goes before a task's box that GFM reads as the item's, where the
 *  words start at `column` of their line (`taskBoxAt`), and before the colons of a directive,
 *  which Dispatch reads as a block or refuses (`browserLineReason`). It goes before the first
 *  character of a reference definition, a thematic break, a code fence or an HTML block, which
 *  CommonMark reads in the whole line, `marker` included, the new item's marker and padding that
 *  go before the words on their line: `- --` is a break, though `--` alone is words
 *  (`lineStartOf`, `lineReadsAsText`). The writer's line ends with no spaces or tabs, which
 *  CommonMark drops there. Undefined where GFM reads the words as they stand. */
export function blockSyntaxEscape(
  words: string,
  marker = "",
  column = lineColumn(marker, marker.length)
): number | undefined {
  const line = words.replace(/[ \t]+$/, "");
  if (/^(?:[-+*]|#{1,6})(?:[ \t]|$)|^>/.test(line)) return 0;
  const number = /^\d+(?=[.)](?:[ \t]|$))/.exec(line);
  if (number !== null) return number[0].length;
  if (opensWithBox(line, column)) return 0;
  // A directive's `:::` with more after it, `::name`, and `:name` on a line that holds a `{`
  // (`unsupportedDirectiveReason`).
  if (/^:::.|^::[\w-]/.test(line)) return 0;
  if (/^:[\w-]/.test(line) && line.includes("{")) return 0;
  if (!/^[-*_`~<[]/.test(line)) return undefined;
  return escapeChangesBlocks(`${marker}${words}`, marker.length) ? 0 : undefined;
}

/** Whether a backslash at `at` changes the blocks that `read` reads in `markdown` (`blockKinds`):
 *  micromark with the box's extensions, its tables included (`markdownBlocks`), unless named.
 *  `blocks` is a reading of `markdown` with those blocks, one the key already keeps where given.
 *  A backslash in a paragraph's words escapes a character of them and changes no block, so only
 *  one elsewhere reads the escaped text. */
function escapeChangesBlocks(
  markdown: string,
  at: number,
  read = markdownBlocks,
  blocks = read(markdown)
): boolean {
  if (inParagraph(blocks, at)) return false;
  const escaped = `${markdown.slice(0, at)}\\${markdown.slice(at)}`;
  return blockKinds(blocks) !== blockKinds(read(escaped));
}

/** Where a backslash goes in the words of `item`, an item of the box's reading inside `quotes`
 *  quotes, whose first paragraph opens on its marker line with list markers that read as words
 *  only where that line interrupts a paragraph: an empty item's marker or a number other than 1,
 *  which cannot interrupt one (`interruptsParagraph`), as `2. Kid` in `- 2. Kid` under `Zed`, or
 *  the second `-` of `- -` over a lazy `b`. Where the newline key puts a line with no words right
 *  above the item's line, the marker line it empties at the item's start or the new marker line
 *  of a split at the end of the words before it, the item interrupts no paragraph, and GFM would
 *  read those words as a list. Where it puts the item right under the new item's words
 *  (`underWords`), a line of markers alone (`emptyItemChain`) is still one the box reads as empty
 *  items. The backslash keeps them words, before a bullet or a number's
 *  `.` or `)`, as the editor's writer escapes them at the start of a paragraph's line
 *  (`blockSyntaxEscape`). Judged on the item's own line, after its marker, where they read as a
 *  list once nothing stands above them; undefined where they read as words there too. */
function interruptingWordsEscape(
  text: string,
  item: Item,
  quotes: number,
  underWords: boolean
): number | undefined {
  const words = item.children[0];
  const at = item.position?.start.offset;
  const head = at === undefined ? undefined : markerAt(text, at, quotes);
  const start = words?.type === "paragraph" ? words.position?.start.offset : undefined;
  if (
    head === undefined ||
    start === undefined ||
    lineStart(text, start) !== lineStart(text, head.at)
  ) {
    return undefined;
  }
  const end = words?.position?.end.offset;
  if (markerLineBox(text, head, end !== undefined && end > head.end) !== undefined) {
    return undefined;
  }
  const lead = text.slice(head.at, start);
  const line = text.slice(start, lineEndAt(text, start));
  if (underWords && !emptyItemChain(`${lead}${line}`)) return undefined;
  const escapeAt = blockSyntaxEscape(line, lead, lineColumn(text, start));
  return escapeAt !== undefined && escapeChangesBlocks(`${lead}${line}`, lead.length + escapeAt)
    ? start + escapeAt
    : undefined;
}

/** Where a backslash goes in the line the newline key leaves before its split, whose words start
 *  at `words` in `text` and which ends at `cut`, then `closing`, the marks' closing delimiters the
 *  key writes there. The words that went on past the split read as words with it, but what stays
 *  can read as block syntax: under a paragraph's line, `-`
 *  or `==` underlines a heading, `#`, `***` or `>` opens a block that interrupts the paragraph,
 *  and `-|-`, `:-|-:` or `|-|-|` makes a line above it that holds a `|` a table's header; on a
 *  marker line, `#` makes the item a heading, `-` opens an item in it and `- ---` is a thematic
 *  break. Where a backslash before the line's words, or before a number's `.` or `)`, changes the
 *  blocks GFM reads in the text as `edits` write it, judged with GFM's tables
 *  (`escapeChangesBlocks`) in the reading the key keeps of that text (`micromarkBlocks`), which
 *  the contract reads next, the backslash goes there, as the editor's writer escapes a line that
 *  would read otherwise (`lineReadsAsText` in `packages/envoy/internal/dispatch/pmdoc/escape.go`).
 *  The line after it there is the new marker line, which underlines no line and heads no table, so
 *  the line reads there as it does with the lines before it alone. It goes there too where what
 *  stays is list markers alone, as `2. ` once the words after it go: right under the paragraph's
 *  words the box reads them as empty items (`emptyItemChain`), though GFM reads them as words, and
 *  the writer escapes a bullet or a number's `.` or `)` that opens a line's words. Not on a lazy
 *  line (`lazy`), short of the item's quotes or content column: a blank line before it would leave
 *  the item, so the box reads no empty item of the item there, and markers alone stay more of its
 *  words in both readings. Undefined where the line reads as words, as where its words before
 *  `cut` open with none of the characters that open a block. */
function leftLineEscape(
  text: string,
  { closing, cut, lazy, words }: NonNullable<LineOpenings["left"]>,
  edits: readonly SourceEdit[]
): number | undefined {
  const line = text.slice(words, cut);
  if (!BLOCK_OPENER.test(line)) return undefined;
  const at = words + (NUMBER_DIGITS.exec(line)?.[0].length ?? 0);
  if (!lazy && emptyItemChain(`${line}${closing}`)) return at;
  const written = editedText(text, edits);
  const place = placeAfter(edits)(at);
  return escapeChangesBlocks(written, place, markdownBlocks, micromarkBlocks(written))
    ? at
    : undefined;
}

/** Whether the words from `words` to `cut`, blanks after it aside, are one inline HTML tag of the
 *  words `nodes`. */
function tagAlone(text: string, nodes: readonly Inline[], words: number, cut: number): boolean {
  const end = words + text.slice(words, cut).replace(/[ \t]+$/, "").length;
  return nodes.some(
    ({ position, type }) =>
      type === "html" && position?.start.offset === words && position.end.offset === end
  );
}

/** What goes right before the block syntax at `at` among the words `nodes` to keep it words: a
 *  backslash, but before an HTML tag that starts there an empty inline link, since a backslash
 *  would turn the tag's real atom into text, and the link adds no text leaf or atom. */
function opener(nodes: readonly Inline[], at: number): string {
  return nodes.some((node) => node.type === "html" && node.position?.start.offset === at)
    ? "[]()"
    : "\\";
}

/** The edits that keep the words opening at `at` from reading as block syntax, where
 *  `blockSyntaxEscape` found it `syntaxAt` characters in: a code span there is rewritten
 *  (`newItemCodeSpan`), and other syntax gets its opener (`opener`). */
function openingSyntaxEdits(
  text: string,
  nodes: readonly Inline[],
  at: number,
  syntaxAt: number | undefined
): readonly SourceEdit[] {
  if (syntaxAt === undefined) return [];
  const span = codeSpanAt(text, nodes, at);
  if (span !== undefined) return newItemCodeSpan(text, span, at).edits;
  const place = at + syntaxAt;
  return [{ end: place, start: place, text: opener(nodes, place) }];
}

/** Where the GFM table among the blocks `nodes`, read through each block that holds blocks
 *  (`holdsBlocks`), that holds the line that starts at `line` in `text` as one of its rows, its
 *  header row, its delimiter row or a body row, starts: where the line of its header row starts.
 *  Undefined where no table holds that line. */
function tableAt(text: string, nodes: readonly Block[], line: number): number | undefined {
  for (const node of nodes) {
    if (holdsBlocks(node)) {
      const inner = tableAt(text, node.children, line);
      if (inner !== undefined) return inner;
      continue;
    }
    const from = node.position?.start.offset;
    const to = node.position?.end.offset;
    if (node.type !== "table" || from === undefined || to === undefined) continue;
    const header = lineStart(text, from);
    if (header <= line && line <= to) return header;
  }
  return undefined;
}

/** Where words start, past each line's reader-owned block prefix, on each line
 *  of `text` from the one that starts at `from` to the one that holds `to` that no GFM table among
 *  `nodes` holds as a row under its header row (`tableAt`): the lines of the new item's words under
 *  its first line that can read as a table's delimiter row only after the key (`listNewlineEdit`).
 *  A table's header row is one of them: where it reads as a delimiter row too, as `-|-`, the line
 *  the key puts right above it can head a table over it, where a paragraph's line that held more
 *  cells stood above it before the key. In that header, a leading framing pipe stays syntax:
 *  escaping it would put a literal pipe in the first cell, so the escape goes before the first
 *  cell's words instead. None where `from` is 0, which no line under another starts at. */
export function rowsOutsideTables(
  text: string,
  nodes: readonly Block[],
  from: number,
  to: number
): number[] {
  const rows: number[] = [];
  for (let at = from; at > 0 && at <= to; at = text.indexOf("\n", at) + 1) {
    const header = tableAt(text, nodes, at);
    if (header !== undefined && header !== at) continue;
    const words = sourceLine(text, at).contentStart;
    const frame =
      header === at
        ? (/^\|[ \t]*/.exec(text.slice(words, lineEndAt(text, at)))?.[0].length ?? 0)
        : 0;
    rows.push(words + frame);
  }
  return rows;
}

/** Paragraph-line openings inside `nodes` from the line at `from` that can become block syntax.
 *  `at` is the character a backslash escapes, a number's punctuation rather than its digit.
 *  `markers` identifies literal text consisting only of list markers: the box can read such a
 *  line as empty items even where micromark still reads paragraph words. A code span's bytes are
 *  never such literal text. */
function paragraphOpeningWords(
  text: string,
  nodes: readonly Block[],
  from: number
): { readonly at: number; readonly markers: boolean }[] {
  const lines: { readonly at: number; readonly markers: boolean }[] = [];
  const visit = (blocks: readonly Block[]) => {
    for (const block of blocks) {
      if (holdsBlocks(block)) {
        visit(block.children);
        continue;
      }
      const start = block.position?.start.offset;
      const end = block.position?.end.offset;
      if (block.type !== "paragraph" || start === undefined || end === undefined || end < from) {
        continue;
      }
      for (let at = lineStart(text, Math.max(start, from)); ; ) {
        const words = sourceLine(text, at).contentStart;
        const slice = text.slice(words, lineEndAt(text, at));
        if (BLOCK_OPENER.test(slice) && !opensWithBox(slice, lineColumn(text, words))) {
          const literal = block.children.some(
            (node) =>
              node.type === "text" &&
              node.position !== undefined &&
              node.position.start.offset !== undefined &&
              node.position.end.offset !== undefined &&
              node.position.start.offset <= words &&
              words < node.position.end.offset
          );
          lines.push({
            at: words + (NUMBER_DIGITS.exec(slice)?.[0].length ?? 0),
            markers: literal && emptyItemChain(slice),
          });
        }
        const next = text.indexOf("\n", at);
        if (next === -1 || next >= end) break;
        at = next + 1;
      }
    }
  };
  visit(nodes);
  return lines;
}

/** Puts `edit` among `edits`, which stay in order of `start`. */
function putEdit(edits: SourceEdit[], edit: SourceEdit): void {
  edits.push(edit);
  edits.sort((a, b) => a.start - b.start);
}

/** The escapes of the words that the split moves (`escapes`) and of the new item's first words
 *  (`newWords`, among the words `nodes`) go in among `edits` after any move of their lines, and
 *  after the new marker line where one goes right before the words; a code span that goes on its
 *  first line takes in its later lines, and so the moves of those lines go (`newItemCodeSpan`).
 *  Where split marks open again on a later line, which happens only where no escape goes in, they
 *  open again after any move of that line, a link before that line's blanks and the marks inside
 *  it after them (`reopens`). It is never a code span: the split inside words reopens later only
 *  outside code, and one at the end of a line's words never falls inside a code span that goes on
 *  past the line, which the list keys keep whole (`unitEdge`). */
function movedWordsEscapes(
  text: string,
  nodes: readonly Inline[],
  form: SplitForm,
  edits: SourceEdit[]
): void {
  const opening = form.openings.newWords;
  const newWords =
    opening === undefined
      ? []
      : openingSyntaxEdits(
          text,
          nodes,
          opening.at,
          blockSyntaxEscape(
            text.slice(opening.at, lineEndAt(text, opening.at)),
            opening.marker,
            lineColumn(editedText(text, edits), placeAfter(edits)(opening.at))
          )
        );
  const escapes = [...form.escapes, ...newWords];
  const added = form.reopens.length === 0 ? escapes : form.reopens;
  for (const taken of added) {
    for (let index = edits.length - 1; index >= 0; index--) {
      const from = edits[index].start;
      if (from > taken.start && from < taken.end) edits.splice(index, 1);
    }
  }
  if (added.length > 0) {
    edits.push(...added);
    edits.sort((a, b) => a.start - b.start);
  }
}

/** The backslash of the line the split leaves (`left`, `leftLineEscape`), among `edits`, unless
 *  that line holds an inline HTML tag alone, which starts at `tagAt`. Returns how many characters
 *  it puts in before the caret. */
function leftLineEscapes(
  text: string,
  form: SplitForm,
  tagAt: number | undefined,
  edits: SourceEdit[]
): number {
  const { left } = form.openings;
  const at =
    left === undefined || tagAt !== undefined ? undefined : leftLineEscape(text, left, edits);
  if (at === undefined) return 0;
  putEdit(edits, { end: at, start: at, text: "\\" });
  return 1;
}

/** The item a split at its start leads with the new marker stands under the marker line the key
 *  empties, and the items of the sublists a split moves into the new item stand under the new
 *  marker line, the first of them where the key writes it with no words (`wordsOnMarker`) and the
 *  split paragraph does not go on under it (`goesOn`), or under the new item's blocks: list
 *  markers that open their words, which read as words only where the item's line interrupts a
 *  paragraph, keep a backslash among `edits` (`interruptingWordsEscape`). So do the nested items
 *  that share such an item's line, which stand under the same line; one on a later line stands
 *  under that item's own lines, which move with it, so its markers read as before. Where the new
 *  empty item goes above the words on the split item's own line (`aboveWords`), it reaches only the
 *  markers that share that line: each later line keeps the lines above it. A sublist whose first
 *  marker goes on the new item's line (`joins`) opens with no such words. */
function shiftedItemEscapes(
  text: string,
  context: SplitContext,
  form: SplitForm,
  edits: SourceEdit[]
): void {
  const { aboveWords, atEnd, atStart, found, goesOn, paragraph, start } = context;
  const blocks: readonly Block[] = found.item.children;
  const splitAt = paragraph === undefined ? -1 : blocks.indexOf(paragraph);
  const shifted: { readonly item: Item; readonly underWords: boolean }[] = [];
  const addShifted = (item: Item, underWords: boolean): void => {
    shifted.push({ item, underWords });
    const line = lineStart(text, item.position?.start.offset ?? 0);
    const visit = (nodes: readonly Block[]): void => {
      for (const block of nodes) {
        if (block.type === "list") {
          for (const child of block.children) {
            const at = child.position?.start.offset;
            if (at !== undefined && lineStart(text, at) === line) addShifted(child, underWords);
          }
        } else if (holdsBlocks(block)) {
          visit(block.children);
        }
      }
    };
    visit(item.children);
  };
  if (atStart) {
    addShifted(found.item, false);
  } else if (splitAt !== -1 && form.joins !== true) {
    const next = blocks[splitAt + 1];
    const bare = atEnd && !goesOn && form.wordsOnMarker !== true;
    for (const block of blocks.slice(splitAt + 1)) {
      if (block.type !== "list") continue;
      for (const item of block.children) {
        addShifted(item, !(bare && block === next && item === block.children[0]));
      }
    }
  }
  for (const { item, underWords } of shifted) {
    const itemAt = item.position?.start.offset;
    if (aboveWords && (itemAt === undefined || lineStart(text, itemAt) !== start)) continue;
    const at = interruptingWordsEscape(text, item, found.quotes, underWords);
    if (at === undefined || edits.some((edit) => edit.start <= at && at < edit.end)) continue;
    putEdit(edits, { end: at, start: at, text: "\\" });
  }
}

/** `item`, an item of the box's reading, and each item it holds, through each block that holds
 *  blocks (`holdsBlocks`), in document order. */
function heldItems(item: Item): Item[] {
  const items: Item[] = [];
  const visit = (blocks: readonly Block[]) => {
    for (const block of blocks) {
      if (block.type === "listItem") items.push(block);
      if (holdsBlocks(block)) visit(block.children);
    }
  };
  visit([item]);
  return items;
}

/** GFM reads `[\t]` as a task's box only where its tab takes one column, so a line of the split
 *  item that the key moves to another column, as a number that gains a digit moves its later lines
 *  (`shiftLaterLines`) and a split at the start moves a footnote definition's first line to the
 *  definition's indent, can make that box words or words that box. Where such a box opens the
 *  first words of an item that holds words after it, the item `found` holds or that item itself,
 *  and its reading changes once `edits` are made, it is written to keep that reading among
 *  `edits`: as `[ ]` where it was a task's unchecked box, as the editor writes it, and with a
 *  backslash before it where it was words, as the editor escapes it. A box an edit already
 *  rewrites or escapes stays as that edit writes it. Returns where the caret, at `caret`, ends once
 *  the backslashes go in. */
function tabBoxSpellings(
  text: string,
  { found, leftLine }: SplitContext,
  edits: SourceEdit[],
  caret: number
): number {
  const placed = placeAfter(edits);
  const written = editedText(text, edits);
  let lineCaret = caret;
  for (const item of heldItems(found.item)) {
    const first = item.children[0];
    const at = first?.type === "paragraph" ? first.position?.start.offset : undefined;
    const end = first?.position?.end.offset;
    const itemAt = item.position?.start.offset;
    if (at === undefined || end === undefined || itemAt === undefined) continue;
    if (!text.startsWith("[\t]", at) || !opensItemContent(text, itemAt, at)) continue;
    if (!/^(?:[ \t]*\r?\n|[ \t]+[^ \t\r\n])/.test(text.slice(at + TASK_BOX_WIDTH, end))) continue;
    const rewritten = edits.some(
      (edit) =>
        (edit.start <= at + 1 && at < edit.end) ||
        (edit.start === at && edit.end === at && edit.text === "\\")
    );
    if (rewritten) continue;
    const task = taskBoxAt(text, at, "gfm");
    if (task === taskBoxAt(written, placed(at), "gfm")) continue;
    if (task) {
      putEdit(edits, { end: at + 2, start: at + 1, text: " " });
      continue;
    }
    if (placed(at) < lineCaret + leftLine.shift) lineCaret++;
    putEdit(edits, { end: at, start: at, text: "\\" });
  }
  return lineCaret;
}

/** Every other opening of a paragraph line of the item (`paragraphOpeningWords`) takes its opener
 *  among `edits` (`opener`) where it reads as block syntax in the text the key writes, judged
 *  against the whole written item, since a changed lazy line can alter a later line's interruption
 *  state: an opening GFM already read as block syntax before the key keeps that reading, since the
 *  key did not change it and an opener would change what micromark read there. Each text is judged
 *  in the reading the key keeps of it (`micromarkBlocks`): the text before the key, and the text
 *  the key writes, which the contract reads next. A literal marker-only paragraph line that the
 *  split moves into the new item is judged so in the box's reading instead (`boxBlocks`), which can
 *  read empty items there once the line that kept them apart changes, and which micromark reads in
 *  the form that puts a blank line before each run of such empty items (`checkedNewline`); a new
 *  empty item above the split item's words (`aboveWords`) moves none. Their original text nodes,
 *  not code-span bytes, show which markers are literal. The opening at `tagAt`, an inline HTML tag
 *  alone on the line the split leaves, stays as written. Returns where the caret, at `caret`, ends
 *  once the openers go in. */
function paragraphOpeningEscapes(
  text: string,
  context: SplitContext,
  tagAt: number | undefined,
  edits: SourceEdit[],
  caret: number
): number {
  const { aboveWords, found, head, leftLine, nodes, place } = context;
  const openings = paragraphOpeningWords(text, found.item.children, lineStart(text, head.at));
  const splitLine = lineStart(text, place);
  const covered = (words: number) =>
    edits.some(
      (edit) =>
        (edit.start <= words && words < edit.end) ||
        (edit.start === words && edit.end === words && edit.text === "\\")
    );
  let lineCaret = caret;
  for (const { at: words, markers } of openings) {
    if (covered(words) || words === tagAt) continue;
    const at = placeAfter(edits)(words);
    const box = markers && !aboveWords && lineStart(text, words) > splitLine;
    const [read, kept] = box ? [boxBlocks, boxBlocks] : [markdownBlocks, micromarkBlocks];
    const written = editedText(text, edits);
    if (
      !escapeChangesBlocks(written, at, read, kept(written)) ||
      escapeChangesBlocks(text, words, read, kept(text))
    ) {
      continue;
    }
    const put = opener(nodes, words);
    if (at < lineCaret + leftLine.shift) lineCaret += put.length;
    putEdit(edits, { end: words, start: words, text: put });
  }
  return lineCaret;
}

/** Judged in the text as the key writes it, where no edit takes it in, as one that puts a code
 *  span on the new item's first line can (`newItemCodeSpan`), a line of the new item's words under
 *  its first line reads as a table's row only as its delimiter row, under a header row of as many
 *  cells right above it: `-|-` under `x | y`, the end of `a | x | y`, or under a lazy line `x | y`
 *  the key moves to the new item's content column (`rows`). A backslash goes among `edits` before
 *  its first character, as on the line the split leaves, so GFM reads the new item's words as a
 *  paragraph. The escaped row can head a table in turn, over the line under it, so the text is
 *  judged again after each, in the reading the key keeps of it (`micromarkBlocks`). */
function tableRowEscapes(text: string, form: SplitForm, edits: SourceEdit[]): void {
  let pending = form.openings.rows.filter(
    (row) => !edits.some((edit) => edit.start <= row && row < edit.end)
  );
  while (pending.length > 0) {
    const written = editedText(text, edits);
    const tables = micromarkBlocks(written);
    const placed = placeAfter(edits);
    const row = pending.find((at) => {
      const line = lineStart(written, placed(at));
      const header = tableAt(written, tables, line);
      return header !== undefined && written.indexOf("\n", header) + 1 === line;
    });
    if (row === undefined) break;
    pending = pending.filter((at) => at !== row);
    putEdit(edits, { end: row, start: row, text: "\\" });
  }
}

/** The escape pass of a split's `edits` (`SplitForm`), which come in order of `start` and leave
 *  the caret at `caret`; returns where the caret ends once the escapes go in. Each line opening of
 *  the written item is judged by its own rule, in this order, and one that a rule escapes is not
 *  escaped again: the words the split moves (`movedWordsEscapes`), the line it leaves
 *  (`leftLineEscapes`), the items it moves (`shiftedItemEscapes`), the `[\t]` boxes whose lines it
 *  moves (`tabBoxSpellings`), every other opening of a paragraph line of the item
 *  (`paragraphOpeningEscapes`), and the rows of the new item's words that would read as a table's
 *  (`tableRowEscapes`). */
export function escapeLineOpenings(
  text: string,
  context: SplitContext,
  form: SplitForm,
  edits: SourceEdit[],
  caret: number
): number {
  movedWordsEscapes(text, context.nodes, form, edits);
  const { left } = form.openings;
  // No Markdown spelling keeps an inline HTML tag alone at a line's start as inline HTML, a
  // backslash would turn it into visible words, and the editor's own writer stores it there as it
  // stands, so a tag the split leaves alone on its line stays as written.
  const tagAt =
    left !== undefined && left.closing === "" && tagAlone(text, context.nodes, left.words, left.cut)
      ? left.words
      : undefined;
  const lineCaret = caret + leftLineEscapes(text, form, tagAt, edits);
  shiftedItemEscapes(text, context, form, edits);
  const boxed = tabBoxSpellings(text, context, edits, lineCaret);
  const ended = paragraphOpeningEscapes(text, context, tagAt, edits, boxed);
  tableRowEscapes(text, form, edits);
  return ended;
}
