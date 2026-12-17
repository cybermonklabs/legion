import {
  boxBlocks,
  type ContainerPrefix,
  containerPrefix,
  micromarkBlocks,
  readsEmptyItems,
  sourceLine,
} from "./textarea-list-box-reading";
import { newItemCodeSpan } from "./textarea-list-code-span";
import { editedText, placeAfter, type SourceEdit } from "./textarea-list-edits";
import { codeSpanAt } from "./textarea-list-inline";
import {
  lineColumn,
  markerAt,
  opensDirective,
  opensTask,
  opensWithBlockOpener,
  opensWithBox,
  taskBoxAt,
} from "./textarea-list-marker";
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
import { holdsBlocks, inParagraph, itemsInItems } from "./textarea-list-tree";

/**
 * Where the newline key puts a backslash, or another escape, at the start of a line of the item it
 * writes, so that GFM reads as words what were words before the key: one pass over the line
 * openings of the written item (`escapeLineOpenings`), with the rule of each.
 */

/** The digits of a number before its `.` or `)`: a backslash that keeps the number words goes
 *  after them, before that punctuation. */
const NUMBER_DIGITS = /^\d+(?=[.)])/;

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
 *  (`needsInlineEscape`). It goes before a box that GFM or the box reads as the item's task where
 *  the words start at `column` of their line, the paragraph's words going on past the line where
 *  `goesOn` (`opensTask`), and before the colons of a directive (`opensDirective`). It goes before
 *  the first character of a reference definition, a thematic break, a code fence or an HTML block,
 *  which CommonMark reads in the whole line, `marker` included, the new item's marker and padding
 *  that go before the words on their line: `- --` is a break, though `--` alone is words
 *  (`lineStartOf`, `lineReadsAsText`). The writer's line ends with no spaces or tabs, which
 *  CommonMark drops there. A box stays as written on a later line of the item's words, under a
 *  marker line with no words (`marker` empty): GFM and the box read a task on the marker line
 *  alone. Undefined where GFM reads the words as they stand. */
export function blockSyntaxEscape(
  words: string,
  marker: string,
  column = lineColumn(marker, marker.length),
  goesOn = true
): number | undefined {
  const line = words.replace(/[ \t]+$/, "");
  if (/^(?:[-+*]|#{1,6})(?:[ \t]|$)|^>/.test(line)) return 0;
  const number = /^\d+(?=[.)](?:[ \t]|$))/.exec(line);
  if (number !== null) return number[0].length;
  if (marker !== "" && opensTask(line, column, goesOn)) return 0;
  if (opensDirective(line)) return 0;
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
 *  stays is list markers alone, as `2. ` once the words after it go, and the box reads them as
 *  empty items in the text as `edits` write it (`readsEmptyItems`), though GFM reads them as
 *  words, as the writer escapes a bullet or a number's `.` or `)` that opens a line's words. Not
 *  where the box reads them as more of the paragraph's words too, as on a lazy line (`lazy`), short
 *  of the item's quotes or content column, which a blank line before it would leave: there no
 *  reading reads a block, and the line stays as written. Undefined where the line reads as words,
 *  as where its words before `cut` open with none of the characters that open a block. */
function leftLineEscape(
  text: string,
  { cut, lazy, words }: NonNullable<LineOpenings["left"]>,
  edits: readonly SourceEdit[]
): number | undefined {
  const line = text.slice(words, cut);
  if (!opensWithBlockOpener(line, { digits: true })) return undefined;
  const at = words + (NUMBER_DIGITS.exec(line)?.[0].length ?? 0);
  const written = editedText(text, edits);
  const place = placeAfter(edits)(at);
  if (!lazy && readsEmptyItems(written, lineStart(written, place))) return at;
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
      // The lines go down the paragraph as its words do, so one pass over the words finds the
      // node each opening stands in: the first that ends past it, as siblings never overlap.
      const { children } = block;
      let child = 0;
      for (let at = lineStart(text, Math.max(start, from)); ; ) {
        const words = sourceLine(text, at).contentStart;
        const slice = text.slice(words, lineEndAt(text, at));
        if (
          opensWithBlockOpener(slice, { digits: true }) &&
          !opensWithBox(slice, lineColumn(text, words))
        ) {
          while (
            child < children.length &&
            (children[child].position?.end.offset ?? words) <= words
          ) {
            child++;
          }
          const node = children[child];
          const nodeStart = node?.position?.start.offset;
          const literal = node?.type === "text" && nodeStart !== undefined && nodeStart <= words;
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
 *  Where split marks open again on a later line, they open again after any move of that line, a
 *  link before that line's blanks and the marks inside it after them (`reopens`), and before the
 *  escapes of the words they open, which stand after them. It is never a code span: the split
 *  inside words reopens later only outside code, and one at the end of a line's words never falls
 *  inside a code span that goes on past the line, which the list keys keep whole (`unitEdge`). */
function movedWordsEscapes(
  text: string,
  nodes: readonly Inline[],
  form: SplitForm,
  edits: SourceEdit[]
): void {
  const opening = form.openings.newWords;
  const lineEnd = opening === undefined ? 0 : lineEndAt(text, opening.at);
  const newWords =
    opening === undefined
      ? []
      : openingSyntaxEdits(
          text,
          nodes,
          opening.at,
          blockSyntaxEscape(
            text.slice(opening.at, lineEnd),
            opening.marker,
            lineColumn(editedText(text, edits), placeAfter(edits)(opening.at)),
            (nodes.at(-1)?.position?.end.offset ?? 0) > lineEnd
          )
        );
  const added = [...form.reopens, ...form.escapes, ...newWords];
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

/** Whether an edit among `edits` already writes a character of `at` to `last`, or puts a backslash
 *  right before `at`: an opening there stays as that edit writes it. */
function covered(edits: readonly SourceEdit[], at: number, last = at): boolean {
  return edits.some(
    (edit) =>
      (edit.start <= last && at < edit.end) ||
      (edit.start === at && edit.end === at && edit.text === "\\")
  );
}

/** GFM reads `[\t]` as a task's box only where its tab takes one column, so a line of the split
 *  item that the key moves to another column, as a number that gains a digit moves its later lines
 *  (`shiftLaterLines`) and a split at the start moves a footnote definition's first line to the
 *  definition's indent, can make that box words or words that box. Where such a box opens the
 *  first words of an item at its first content (`opensItemContent`), the item `found` holds or that
 *  item itself, and was words that the move makes a task's box, a backslash goes before it among
 *  `edits`, as the editor escapes it, which keeps the box's bytes: also a box alone, which GFM
 *  reads as words until words follow it, since a word typed after it later would make it a task.
 *  A task's box the move makes words keeps its bytes too, which the line's content holds: no form
 *  keeps that task, and the contract changes nothing (`checkedNewline`). A box an edit already
 *  rewrites or escapes stays as that edit writes it. Returns where the caret, at `caret`, ends once
 *  the backslashes go in. */
function tabBoxEscapes(
  text: string,
  { found, leftLine }: SplitContext,
  edits: SourceEdit[],
  caret: number
): number {
  // `written` and `inWritten` hold the edits as they stand before the loop puts a backslash among
  // them, so a box's place there comes from those edits alone; the caret's test reads the edits as
  // they stand at each box, so it counts each backslash put so far.
  const written = editedText(text, edits);
  const inWritten = placeAfter([...edits]);
  let lineCaret = caret;
  const items = [found.item, ...Array.from(itemsInItems(found.item.children), (each) => each.item)];
  for (const item of items) {
    const first = item.children[0];
    const at = first?.type === "paragraph" ? first.position?.start.offset : undefined;
    const itemAt = item.position?.start.offset;
    if (at === undefined || itemAt === undefined) continue;
    if (!text.startsWith("[\t]", at) || !opensItemContent(text, itemAt, at)) continue;
    if (covered(edits, at, at + 1) || taskBoxAt(text, at, "gfm")) continue;
    if (!taskBoxAt(written, inWritten(at), "gfm")) continue;
    if (placeAfter(edits)(at) < lineCaret + leftLine.shift) lineCaret++;
    putEdit(edits, { end: at, start: at, text: "\\" });
  }
  return lineCaret;
}

/** An opening of a paragraph line of the item (`paragraphOpeningWords`) as the escape rule judges
 *  it: where its words start in `text` (`words`), where its opener goes in the text the key writes
 *  with the openers put before it (`at`), and whether the box's reading judges it (`box`). */
interface Opening {
  readonly words: number;
  readonly at: number;
  readonly box: boolean;
}

/** Walks the openings of the item's paragraph lines in order (`paragraphOpeningWords`), each one
 *  `escapes` says takes its opener put among `edits` (`opener`), and the caret at `caret` moved past
 *  each one put before it; `escapes` reads the text as those edits write it (`written`). The
 *  opening at `tagAt`, and one an edit already writes, stay as written. Returns the openings
 *  judged and where the caret ends. */
function walkOpenings(
  text: string,
  context: SplitContext,
  tagAt: number | undefined,
  edits: SourceEdit[],
  caret: number,
  escapes: (opening: Opening, written: () => string) => boolean
): { readonly judged: readonly Opening[]; readonly caret: number } {
  const { aboveWords, found, head, leftLine, nodes, place } = context;
  const openings = paragraphOpeningWords(text, found.item.children, lineStart(text, head.at));
  const splitLine = lineStart(text, place);
  const judged: Opening[] = [];
  let lineCaret = caret;
  let written: string | undefined;
  // The openings come down the item and `edits` stay in order of `start`, so an edit that ends
  // before one opening ends before every later one: what such edits put in is counted once, and
  // each opening reads only the edits that reach it.
  let behind = 0;
  let shift = 0;
  for (const { at: words, markers } of openings) {
    for (; behind < edits.length && edits[behind].end < words; behind++) {
      shift += edits[behind].text.length - (edits[behind].end - edits[behind].start);
    }
    let past = behind;
    while (past < edits.length && edits[past].start <= words) past++;
    const near = edits.slice(behind, past);
    if (covered(near, words) || words === tagAt) continue;
    const at = shift + placeAfter(near)(words);
    const opening = {
      at,
      box: markers && !aboveWords && lineStart(text, words) > splitLine,
      words,
    };
    judged.push(opening);
    if (!escapes(opening, () => (written ??= editedText(text, edits)))) continue;
    const put = opener(nodes, words);
    if (at < lineCaret + leftLine.shift) lineCaret += put.length;
    putEdit(edits, { end: words, start: words, text: put });
    written = undefined;
  }
  return { caret: lineCaret, judged };
}

/** A line of a text without its containers (`ContainerPrefix`): what it holds past them, the
 *  columns of blanks before its words written as spaces (`words`), and where its words start in
 *  the text (`first`) and in `words` (`indent`). */
interface BareLine {
  readonly prefix: ContainerPrefix;
  readonly words: string;
  readonly first: number;
  readonly indent: number;
}

/** The comment that parts the snippets of one confirm read (`batchedOpeningEscapes`): after a
 *  blank line at a line's start it closes every list and quote and opens nothing. */
const SNIPPET_BREAK = "\n\n<!--x-->\n\n";

/** The block of `blocks` that holds no other and stands over `at`, if any. */
function leafAt(blocks: readonly Block[], at: number): Block | undefined {
  for (const block of blocks) {
    const start = block.position?.start.offset ?? Infinity;
    const end = block.position?.end.offset ?? -1;
    if (at < start || at > end) continue;
    return holdsBlocks(block) ? leafAt(block.children, at) : block;
  }
  return undefined;
}

/** The openers of the item's paragraph lines (`sequentialOpeningEscapes`) put in all at once: each
 *  opening that the text the key writes reads as no paragraph before them takes one, and one GFM
 *  read of a snippet of each opening's lines confirms that each takes one exactly where the rule,
 *  which judges them one after another, puts one: where the line reads as no paragraph and its
 *  opener changes the blocks GFM reads. The lines above an opening stand there as the openers put
 *  them, and those below it as the rule finds them, with no opener; a line's blocks follow from the
 *  lines above it and the one below it alone, so a snippet holds the opening's line, without its
 *  containers, under the line above it where that one is a line of the same paragraph, and over
 *  the line below it in the same containers, once with no opener and once with its opener. Returns
 *  where the caret ends, its openers among `edits`; undefined, `edits` as they were, where the read
 *  disagrees, or where the read has no snippet to judge by: an opening the box judges, one GFM read
 *  as block syntax before the key, one in a block the lines above it opened, or a line above it in
 *  other containers. */
function batchedOpeningEscapes(
  text: string,
  context: SplitContext,
  tagAt: number | undefined,
  edits: SourceEdit[],
  caret: number
): number | undefined {
  const blank = walkOpenings(text, context, tagAt, [...edits], caret, () => false);
  if (blank.judged.length === 0) return caret;
  const before = micromarkBlocks(text);
  if (blank.judged.some((each) => each.box || !inParagraph(before, each.words))) return undefined;
  const first = micromarkBlocks(editedText(text, edits));
  const chosen = new Set(
    blank.judged.filter((each) => !inParagraph(first, each.at)).map((each) => each.words)
  );
  if (chosen.size === 0) return caret;
  const put = [...edits];
  const walked = walkOpenings(text, context, tagAt, put, caret, ({ words }) => chosen.has(words));
  const written = editedText(text, put);
  const after = micromarkBlocks(written);
  const { nodes } = context;
  const openings = new Map(walked.judged.map((each) => [lineStart(written, each.at), each]));
  const bare = (start: number): BareLine | undefined => {
    const prefix = containerPrefix(written, start);
    if (prefix === undefined) return undefined;
    let line = written.slice(start, lineEndAt(written, start));
    const opening = openings.get(start);
    if (opening !== undefined && chosen.has(opening.words)) {
      const at = opening.at - start;
      line = `${line.slice(0, at)}${line.slice(at + opener(nodes, opening.words).length)}`;
    }
    const past = prefix.end - start;
    const firstAt = start + past + (line.slice(past).length - line.slice(past).trimStart().length);
    const indent = Math.max(0, lineColumn(written, firstAt) - prefix.column);
    const words = `${" ".repeat(indent)}${line.slice(firstAt - start)}`;
    return { first: firstAt, indent, prefix, words };
  };
  const contained = (line: BareLine | undefined, own: BareLine) =>
    line !== undefined &&
    line.prefix.column === own.prefix.column &&
    line.prefix.quotes === own.prefix.quotes;
  let source = "";
  const pairs: { readonly words: number; readonly at: number; readonly from: number }[][] = [];
  for (const opening of walked.judged) {
    const start = lineStart(written, opening.at);
    const own = bare(start);
    if (own === undefined) return undefined;
    const upper = start === 0 ? undefined : bare(lineStart(written, start - 1));
    const continued = upper !== undefined && inParagraph(after, upper.first);
    if (continued && !contained(upper, own)) return undefined;
    const leaf = continued ? undefined : leafAt(after, own.first);
    if ((leaf?.position?.start.offset ?? start) < start) return undefined;
    const below = written.indexOf("\n", start) + 1;
    const lower = below === 0 || below >= written.length ? undefined : bare(below);
    const head = continued ? `${upper.words}\n` : "";
    const tail = lower !== undefined && contained(lower, own) ? `\n${lower.words}` : "";
    const column = own.indent + opening.at - own.first;
    pairs.push(
      [
        own.words,
        `${own.words.slice(0, column)}${opener(nodes, opening.words)}${own.words.slice(column)}`,
      ].map((words) => {
        const from = source.length;
        source += `${head}${words}${tail}${SNIPPET_BREAK}`;
        return { at: from + head.length + column, from, words: opening.words };
      })
    );
  }
  const read = markdownBlocks(source);
  const within = (from: number) => {
    const to = source.indexOf(SNIPPET_BREAK, from);
    return read.filter(
      (block) =>
        (block.position?.start.offset ?? -1) >= from && (block.position?.end.offset ?? -1) <= to
    );
  };
  for (const [plain, escaped] of pairs) {
    const kept = within(plain.from);
    const takes =
      !inParagraph(kept, plain.at) && blockKinds(kept) !== blockKinds(within(escaped.from));
    if (takes !== chosen.has(plain.words)) return undefined;
  }
  edits.splice(0, edits.length, ...put);
  return walked.caret;
}

/** The openers of the item's paragraph lines, judged one after another (`walkOpenings`): every
 *  other opening of a paragraph line of the item (`paragraphOpeningWords`) takes its opener among
 *  `edits` (`opener`) where it reads as block syntax in the text the key writes, judged against the
 *  whole written item, since a changed lazy line can alter a later line's interruption state: an
 *  opening GFM already read as block syntax before the key keeps that reading, since the key did
 *  not change it and an opener would change what micromark read there. Each text is judged in the
 *  reading the key keeps of it (`micromarkBlocks`): the text before the key, and the text the key
 *  writes, which the contract reads next. A literal marker-only paragraph line that the split moves
 *  into the new item is judged so in the box's reading instead (`boxBlocks`), which can read empty
 *  items there once the line that kept them apart changes, and which micromark reads in the form
 *  that puts a blank line before each run of such empty items (`checkedNewline`); a new empty item
 *  above the split item's words (`aboveWords`) moves none. Their original text nodes, not
 *  code-span bytes, show which markers are literal. Returns where the caret, at `caret`, ends once
 *  the openers go in. */
function sequentialOpeningEscapes(
  text: string,
  context: SplitContext,
  tagAt: number | undefined,
  edits: SourceEdit[],
  caret: number
): number {
  return walkOpenings(text, context, tagAt, edits, caret, ({ at, box, words }, written) => {
    const [read, kept] = box ? [boxBlocks, boxBlocks] : [markdownBlocks, micromarkBlocks];
    return (
      escapeChangesBlocks(written(), at, read, kept(written())) &&
      !escapeChangesBlocks(text, words, read, kept(text))
    );
  }).caret;
}

/** The openers of the item's paragraph lines, as `sequentialOpeningEscapes` puts them: all at once
 *  where one confirm read agrees (`batchedOpeningEscapes`), one after another where it does not.
 *  The opening at `tagAt`, an inline HTML tag alone on the line the split leaves, stays as written.
 *  Returns where the caret, at `caret`, ends once the openers go in. */
function paragraphOpeningEscapes(
  text: string,
  context: SplitContext,
  tagAt: number | undefined,
  edits: SourceEdit[],
  caret: number
): number {
  return (
    batchedOpeningEscapes(text, context, tagAt, edits, caret) ??
    sequentialOpeningEscapes(text, context, tagAt, edits, caret)
  );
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
 *  moves (`tabBoxEscapes`), every other opening of a paragraph line of the item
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
  const boxed = tabBoxEscapes(text, context, edits, lineCaret);
  const ended = paragraphOpeningEscapes(text, context, tagAt, edits, boxed);
  tableRowEscapes(text, form, edits);
  return ended;
}
