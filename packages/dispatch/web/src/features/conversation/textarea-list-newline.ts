import { fromMarkdown } from "mdast-util-from-markdown";

import { afterOpeners, splitMarks, stripsSpace, unitEdge } from "./textarea-list-inline";
import {
  changesNothing,
  itemDepth,
  itemTabEdit,
  joinEdits,
  lineIsBlank,
  lineTarget,
  moveItem,
  shiftLines,
  writeLine,
} from "./textarea-list-move";
import {
  intendedItem,
  intendedPlace,
  keepsChainItems,
  keepsLaterBlocks,
  keepsOtherBlocks,
  keepsTypedBlocks,
  type MovedBlock,
  readsBack,
} from "./textarea-list-readback";
import {
  type Block,
  blockEnd,
  blockLines,
  boxBlocks,
  caretLineItem,
  contentIndent,
  continuedLine,
  holdsWords,
  type Inline,
  type Item,
  interruptsParagraph,
  isEmptyItemChain,
  itemPlace,
  type List,
  type ListMarker,
  type Located,
  lineEndAt,
  lineStart,
  lineView,
  marker,
  markerAt,
  markerLine,
  markerLineBox,
  type NewlineEdit,
  needsSpaceAt,
  nextMarker,
  openingWords,
  ownLineItem,
  quotedBlankLine,
  readerBlocks,
  type SourceEdit,
  sourceLead,
  sourceLine,
  TABLES,
} from "./textarea-list-source";
import { listTypingEdit } from "./textarea-list-typing";

/**
 * Newline planning: the edit the newline key makes on a list item's line, its own or a later line
 * of its words, which splits the item, or moves out or ends an empty one, and where the caret then
 * stands (`listNewlineEdit`, `emptyItemEdit`). The item moves it shares with Tab are in
 * `textarea-list-move.ts`, the reading of the source and the edit's shape (`NewlineEdit`) in
 * `textarea-list-source.ts` and the marks it splits in `textarea-list-inline.ts`. Making the edit
 * in the box is `textarea-list-keys.ts`'s.
 */

/** Padding is measured in the line the new marker writes, inside the whole box's containers.
 *  The probe word makes the parser expose whether blanks are padding or code indentation. */
function newMarkerReading(
  text: string,
  head: ListMarker,
  lead: string,
  token: string,
  padding: string
): ListMarker {
  const source = `${text.slice(0, head.end)}\n${lead}${token}${padding}x${text.slice(head.end)}`;
  const read = markerAt(source, head.end + 1 + lead.length);
  if (read === undefined) throw new Error("The new marker has no parser content column");
  return read;
}

/** A new marker with no words cannot keep lazy paragraph lines without their missing containers.
 *  A lazy line keeps its own quotes, and the marker line's containers past them go in after those
 *  (`sourceLead`). A missing quote follows directly; before any other piece, a last quote with no
 *  blank needs its own space so the following indent keeps its columns past the quote's content. */
function shiftLaterLines(
  text: string,
  head: ListMarker,
  end: number,
  shift: number,
  quotes: number,
  edits: SourceEdit[],
  blankMarker: boolean,
  after: number
): void {
  const depth = itemDepth(text, head);
  const content = contentIndent(head);
  let lazy = blankMarker;
  for (let at = text.indexOf("\n", after) + 1; at > 0 && at < end; ) {
    const line = sourceLine(text, at);
    const view = lineView(line, quotes);
    const blank = lineIsBlank(text, line, depth);
    if (!blank && lazy && (view.quotes < quotes || view.indent < content)) {
      if (view.quotes === quotes) {
        writeLine(line, content + shift - view.indent, lineTarget(line, depth), edits);
      } else {
        const marker = sourceLine(text, head.at);
        const own = marker.start + lineView(marker, view.quotes).prefixEnd;
        const to = marker.start + head.prefixEnd;
        const nextPiece = marker.pieces.find(
          (piece) =>
            piece.start >= own && piece.start < to && (piece.kind === "quote" || piece.columns > 0)
        );
        const containers = sourceLead(marker, to, own);
        const indent = " ".repeat(content + shift + (head.needsQuoteSpace ? 1 : 0));
        const quoteSpace = view.needsQuoteSpace && nextPiece?.kind !== "quote" ? " " : "";
        writeLine(line, -view.indent, lineTarget(line, depth), edits);
        edits.push({
          end: line.contentStart,
          start: line.contentStart,
          text: `${quoteSpace}${containers}${indent}`,
        });
      }
    } else {
      lazy = false;
      if (shift !== 0 && view.indent >= content && (!blank || line.verbatim)) {
        writeLine(line, shift, lineTarget(line, depth), edits);
      }
    }
    const next = text.indexOf("\n", at);
    if (next === -1) break;
    at = next + 1;
  }
}

/** Where the newline key's new marker line goes in the item whose marker `head` reads, which ends
 *  at `end` inside `quotes` quotes, for a split on the line that ends at `lineEnd`, the marker
 *  line or the later line a mark that the split follows ends on (`place`): right there, or,
 *  where blank lines follow that line and the item goes on after them, at the end of the last
 *  blank line. A marker that ends its line before a blank line starts an empty item,
 *  which would hold none of what follows. Where what follows them is a sublist whose first item
 *  cannot interrupt a paragraph (`interruptsParagraph`), such as an empty item, the words typed on
 *  a marker line right before that sublist would read its first item as more of their paragraph:
 *  there `place` is right after the split's line, and `sublist` reads that first item's marker,
 *  which the new marker line takes in place of the blank lines, but for a task's new item, which
 *  goes before them with its box (`listNewlineEdit`). */
function newItemPlace(
  text: string,
  head: ListMarker,
  end: number,
  quotes: number,
  lineEnd: number
): { readonly place: number; readonly sublist?: ListMarker } {
  let place = lineEnd;
  let at = text.indexOf("\n", lineEnd) + 1;
  while (at > 0 && at < end) {
    if (holdsWords(text, at, quotes)) {
      // After a blank line, a marker indented less than code past the item's content column
      // opens a sublist.
      const next = place === lineEnd ? undefined : markerLine(text, at, quotes);
      return next !== undefined &&
        next.indent < contentIndent(head) + 4 &&
        !interruptsParagraph(next)
        ? { place: lineEnd, sublist: next }
        : { place };
    }
    place = text.indexOf("\n", at);
    at = place + 1;
  }
  return { place: lineEnd };
}

/** Where words go on after the line that ends at `lineEnd`, past each line's reader-owned content
 *  start and the blanks `blanks` reads after it; the end of `text` where no later line holds any. */
function wordsAfterLine(text: string, lineEnd: number, blanks: RegExp): number {
  let next = text.indexOf("\n", lineEnd) + 1;
  while (next > 0) {
    const nextEnd = text.indexOf("\n", next);
    const line = text.slice(next, nextEnd === -1 ? text.length : nextEnd);
    const indent = sourceLine(text, next).contentStart - next;
    const words = indent + (blanks.exec(line.slice(indent))?.[0].length ?? 0);
    if (words < line.length) return next + words;
    next = nextEnd + 1;
  }
  return text.length;
}

/** Whether an unescaped backslash ends the words of the marks split at `cut`, the end of the
 *  innermost one's words before the caret, which start at `wordsStart` among the inline `nodes`.
 *  Such a backslash would escape the first closing delimiter put right after it, and GFM would
 *  read the marks' delimiters as words: right before the end of a line the paragraph goes on
 *  past, it is a hard break, which goes, and anywhere else a backslash of the words, which a
 *  second backslash keeps, as the editor writes it. A backslash that ends a bare web address
 *  belongs to the address, which a delimiter right after it ends, so it ends no words here and
 *  stays as it is. */
function loneBackslashEnds(
  text: string,
  nodes: readonly Inline[],
  wordsStart: number,
  cut: number
): boolean {
  let backslashes = 0;
  while (cut - backslashes > wordsStart && text[cut - 1 - backslashes] === "\\") backslashes++;
  return backslashes % 2 === 1 && unitEdge(text, nodes, cut - 1) === cut - 1;
}

/** Where the words from `wordsStart` to `to` among the inline `nodes` end where the newline key
 *  ends an item's words or closes the marks it splits after them. Where `flanking`, as for
 *  strong, emphasis and strikethrough, which close after no Unicode whitespace, they end before
 *  what of it ends them; else before the spaces and tabs CommonMark drops at a line's end, as a
 *  link keeps the rest (`cut`). `lineEnd` is the end of their line where their paragraph or
 *  heading goes on past that line, and undefined where the line ends it. A backslash that ends the
 *  words right before `lineEnd` is a hard break, whose line break the new marker line's takes the
 *  place of: it goes, with the whitespace before it, and the words end where it was (`end`,
 *  `hardBreak`), as the editor's new item starts with the break. At the end of the paragraph's
 *  or the heading's last line, GFM reads a backslash as a word, which the editor keeps, so it
 *  stays. That one and any other backslash that ends the words left before closing delimiters is
 *  a backslash of the words, which keeps a second one before them (`backslash`,
 *  `loneBackslashEnds`). */
function closingPlace(
  text: string,
  nodes: readonly Inline[],
  wordsStart: number,
  to: number,
  lineEnd: number | undefined,
  flanking: boolean
) {
  const trim = (words: string) => (flanking ? words.trimEnd() : words.replace(/[ \t]+$/, ""));
  const cut = wordsStart + trim(text.slice(wordsStart, to)).length;
  const lone = loneBackslashEnds(text, nodes, wordsStart, cut);
  const hardBreak = lone && cut === lineEnd;
  const end = hardBreak ? wordsStart + trim(text.slice(wordsStart, cut - 1)).length : cut;
  const kept = hardBreak ? loneBackslashEnds(text, nodes, wordsStart, end) : lone;
  return { backslash: kept ? "\\" : "", cut, end, hardBreak };
}

/** The newline key at the end of a link's words on a line of an item's words, the marker line or
 *  a later one, where a hard break ends the line and the link goes on past it with nothing but
 *  blanks: from `from`, where its words before the caret end, before a backslash hard break,
 *  which goes (`listNewlineEdit`), to `closer`, where its closing delimiter starts. Only a link or
 *  a full reference link holds such words, which a flanking mark cannot end with. The editor's
 *  Enter there leaves the new item the hard break alone, which GFM reads as no words, so the
 *  link's words end at `from`, with `backslash` and its closing delimiter right after them, and
 *  the key splits after the link, on the line it now closes on (`listNewlineEdit`): the new item
 *  starts after the link and takes what follows it there. A browser's newline at the caret would
 *  leave a blank line inside the link, and with it the link's delimiters as words. Undefined
 *  where the split after the link is the browser's own. */
function endWordsAt(
  text: string,
  caret: number,
  from: number,
  backslash: string,
  closer: number
): NewlineEdit | undefined {
  const joined = text.slice(0, from) + backslash + text.slice(closer);
  const cut = from + backslash.length;
  const edit = newlineEdit(joined, cut);
  if (edit === undefined) return undefined;
  // The join only prepares the split; a refused split must leave the original text untouched.
  if (edit.start === edit.end && edit.text === "") {
    return { caret, end: caret, start: caret, text: "" };
  }
  // The split's edit of the joined text, widened to take in `from` to `cut`, which stands where
  // the blanks were.
  const start = Math.min(edit.start, from);
  const end = Math.max(edit.end, cut);
  return {
    caret: edit.caret,
    end: end - cut + closer,
    start,
    text: joined.slice(start, edit.start) + edit.text + joined.slice(edit.end, end),
  };
}

/** The list `item` holds right after its first block, where CommonMark reads one whose first
 *  item's marker stands at `at` in `text`, as the sublist after an item's words that
 *  `newItemPlace` finds; undefined anywhere else, as where that marker stands in code. */
function sublistAt(item: Item, at: number): List | undefined {
  const list = item.children[1];
  const start = list?.position?.start.offset;
  return list?.type === "list" && start !== undefined && start === at ? list : undefined;
}

/** Whether the box's own reading of a chain of empty items under an item's words
 *  (`isEmptyItemChain`) holds `read`, the item whose marker line starts at `line` in `written`, on
 *  that line or in the item it stands in. Dispatch's readers read no item there, so the box's
 *  reading decides, as difference (2) of R7 lets it. */
function chainHolds(written: string, line: number, read: Located | undefined): boolean {
  const holder = read?.parent?.position?.start.offset;
  return (
    read !== undefined &&
    (isEmptyItemChain(written, line) ||
      (holder !== undefined && isEmptyItemChain(written, lineStart(written, holder))))
  );
}

/** Where the marker starts of the item that holds `found` in the box's reading, where that item is
 *  an empty item of a chain under an item's words (`isEmptyItemChain`) that opens with the list
 *  `found` stands in, and Dispatch's readers read its line as words of the item above, so they read
 *  none of the chain's items there; undefined anywhere else. */
function chainHolder(text: string, found: Located): number | undefined {
  const at = found.parent?.position?.start.offset;
  if (at === undefined || found.parent?.children[0] !== found.list) return undefined;
  const line = lineStart(text, at);
  if (!isEmptyItemChain(text, line)) return undefined;
  return caretLineItem(text, line, at + 1, readerBlocks(text))?.head.at === at ? undefined : at;
}

/** Where only the box reads a marker-only ancestor before a lift, no raw original can be the
 *  basis for the check. The lifted item is judged at its destination in the text `edit` writes. Raw
 *  and box readings may differ in ancestor depth there, but must name the same marker, quotes and
 *  source holder, and end the item at the same place. Where the raw reading cannot name the box's
 *  holder, a chain the box alone reads holds the item, and that reading decides (`chainHolds`). */
function readsLiftedItem(text: string, edit: NewlineEdit): boolean {
  const written = `${text.slice(0, edit.start)}${edit.text}${text.slice(edit.end)}`;
  const line = lineStart(written, edit.caret);
  const lifted = caretLineItem(written, line, edit.caret, boxBlocks(written));
  if (lifted === undefined) return false;
  const { found, head } = lifted;
  const raw = caretLineItem(written, line, head.at + head.token.length, readerBlocks(written));
  if (
    raw?.head.at === head.at &&
    raw.found.quotes === found.quotes &&
    raw.found.parent?.position?.start.offset === found.parent?.position?.start.offset &&
    blockEnd(written, raw.found.item) === blockEnd(written, found.item)
  ) {
    return true;
  }
  return chainHolds(written, line, found);
}

/** The newline key on an empty marker line, nothing after the marker but maybe an empty task's
 *  box, `[ ]` or `[x]` (`empty`), whose line starts at `start` and whose marker `head` reads, with
 *  the caret at `caret`, as the Proof editor's Enter there: on an empty item, one that holds
 *  nothing beyond that line, or on the last item of a sublist that opens with a sublist of its
 *  own, where its parent holds nothing after its sublist (`newlineEdit`). The last item of a
 *  sublist moves out one level, with what it holds, as Shift+Tab moves it (`itemTabEdit`), and the
 *  caret ends at the end of its marker line. Only an item that opens with a list must also be read
 *  as that item there by Dispatch's readers or the box's reading of a chain of empty items
 *  (`readsLiftedItem`); an item that holds nothing passes only `itemTabEdit`'s `readsBack`. A bare
 *  marker gets the space after it that typing into the item needs. An empty task stays a task, as
 *  the editor lifts one: its moved line keeps the blanks after its box, which becomes unchecked,
 *  or gets one space where none follow it, so the words typed there are the task's. Where the
 *  parent item holds blocks after the sublist, the key changes nothing: the editor's Enter there
 *  puts them in a new item after the moved one, whose marker would go on a line of those blocks.
 *  Any other empty item loses its marker, a task's box with it, and its line
 *  becomes a paragraph line: in a sublist, of the parent item, at that item's content column; at
 *  the first level, outside the list. A blank line, inside the item's quotes, then goes between
 *  that line and each line with words right before and after it, so the words typed there are a
 *  paragraph of their own and the list items around it stay items. The caret ends on that line,
 *  after its indent. Where anything but quotes and blanks stands before the item's marker on its
 *  line, the marker of another item, its parent's, as in `- - `, or that of an item a quote on the
 *  line stands in, as in `- > - `, that line is the other item's marker line, and the key removes
 *  only the empty item's marker: the caret ends where that marker was, and the words typed there
 *  are the other item's, or its quote's. No later line changes: where the text the key writes
 *  would read any other block otherwise (`readsBack`), as where a later item or block that the
 *  empty item kept apart would go on with the item before it, the key changes nothing, and the
 *  text and the caret stay, as Tab and Shift+Tab leave them. */
function emptyItemEdit(
  text: string,
  start: number,
  caret: number,
  found: Located,
  head: ListMarker
): NewlineEdit {
  const still = { caret, end: caret, start: caret, text: "" };
  if (found.parent !== undefined && found.list.children.at(-1) === found.item) {
    if (found.after.length > 0) return still;
    const lift = itemTabEdit(text, start, found, true);
    if (lift !== undefined) {
      if (changesNothing(lift)) return still;
      // A lift moves the existing task, so it keeps the box's separator or supplies one space
      // where none followed it.
      const rest = text.slice(head.at + head.token.length + head.padding.length, head.end);
      const moved = rest === "" ? "" : `[ ]${rest.slice(3) || " "}`;
      const lineEnd = lift.map(head.end) - lift.start;
      const restStart = lineEnd - rest.length;
      const edit = {
        caret: lift.start + restStart + moved.length,
        end: lift.end,
        start: lift.start,
        text: `${lift.replacement.slice(0, restStart)}${moved}${lift.replacement.slice(lineEnd)}`,
      };
      return found.item.children[0]?.type !== "list" || readsLiftedItem(text, edit) ? edit : still;
    }
  }
  // The empty item leaves no block.
  const gone: MovedBlock[] = [{ at: head.at, to: { kind: "gone" } }];
  if (head.split !== undefined) {
    const edit = { end: head.end, start: head.at, text: "" };
    return readsBack(text, [edit], gone) ? { ...edit, caret: head.at } : still;
  }
  const from = start + head.prefixEnd;
  let indent = "";
  if (found.parent !== undefined) {
    const parent = marker(text, found.parent, found.quotes);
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
  if (!readsBack(text, edits, gone)) return still;
  const joined = joinEdits(text, edits[0].start, edits[edits.length - 1].end, edits);
  return {
    caret: from + (above ? blank.length : 0) + indent.length,
    end: joined.end,
    start: joined.start,
    text: joined.replacement,
  };
}

/** The bullet the list of the item whose marker `head` reads takes in place of its own, `*` for
 *  `-` and `-` for `*`, where that marker's line, which starts at `start`, holds nothing after the
 *  marker: where the line ends with three or more markers of that bullet, the last of them this
 *  one, as where the markers of stacked items share a line, CommonMark reads them as a thematic
 *  break and not as list items. Undefined where the line reads as items. */
function otherBullet(text: string, start: number, head: ListMarker): string | undefined {
  if (head.token !== "-" && head.token !== "*") return undefined;
  const pieces = sourceLine(text, start).pieces;
  let run = 0;
  const own = pieces.findIndex((piece) => piece.kind === "list" && piece.start === head.at);
  for (let index = own; index >= 0; index--) {
    const piece = pieces[index];
    if (piece.kind === "space") continue;
    if (piece.kind !== "list" || piece.bytes !== head.token) break;
    run++;
  }
  if (run < 3) return undefined;
  return head.token === "-" ? "*" : "-";
}

/** The kinds of the blocks GFM reads in `markdown`, its tables included (`TABLES`), in document
 *  order, through its lists, items and quotes. */
function blockKinds(markdown: string): string[] {
  const kinds: string[] = [];
  const walk = (nodes: readonly Block[]) => {
    for (const node of nodes) {
      kinds.push(node.type);
      if (node.type === "list" || node.type === "listItem" || node.type === "blockquote") {
        walk(node.children);
      }
    }
  };
  walk(fromMarkdown(markdown, TABLES).children);
  return kinds;
}

/** Where a backslash goes in `words`, the words the newline key puts first in a new item's
 *  content, from there to their line's end, so that GFM reads them as the item's words, as the
 *  Proof editor's Markdown writer escapes the start of a paragraph's line
 *  (`packages/envoy/internal/dispatch/pmdoc/escape.go`). It goes before a bullet, a run of one to
 *  six `#`, or the `.` or `)` after a number, each followed by a space, a tab or the line's end,
 *  which open a list or a heading there, and before a `>`, which opens a quote
 *  (`needsInlineEscape`). It goes before a task's box, which GFM reads as the item's, and before
 *  the colons of a directive, which Dispatch reads as a block or refuses (`browserLineReason`).
 *  It goes before the first character of a thematic break, a code fence or an HTML block, which
 *  CommonMark reads in the whole line, `marker` included, the new item's marker and padding that
 *  go before the words on their line: `- --` is a break, though `--` alone is words
 *  (`lineStartOf`, `lineReadsAsText`). The writer's line ends with no spaces or tabs, which
 *  CommonMark drops there. Undefined where GFM reads the words as they stand. */
function blockSyntaxEscape(words: string, marker = ""): number | undefined {
  const line = words.replace(/[ \t]+$/, "");
  if (/^(?:[-+*]|#{1,6})(?:[ \t]|$)|^>/.test(line)) return 0;
  const number = /^\d+(?=[.)](?:[ \t]|$))/.exec(line);
  if (number !== null) return number[0].length;
  // A task's box (`taskCheckboxText`), a directive's `:::` with more after it, `::name`, and
  // `:name` on a line that holds a `{` (`unsupportedDirectiveReason`).
  if (/^\[[ xX]\](?:[ \t]|$)|^:::.|^::[\w-]/.test(line)) return 0;
  if (/^:[\w-]/.test(line) && line.includes("{")) return 0;
  if (!/^[-*_`~<]/.test(line)) return undefined;
  return escapeChangesBlocks(`${marker}${words}`, marker.length) ? 0 : undefined;
}

/** Whether a backslash at `at` changes the blocks GFM reads in `markdown`, its tables included
 *  (`blockKinds`). */
function escapeChangesBlocks(markdown: string, at: number): boolean {
  const escaped = `${markdown.slice(0, at)}\\${markdown.slice(at)}`;
  return blockKinds(markdown).join(" ") !== blockKinds(escaped).join(" ");
}

/** Where a backslash goes in the line the newline key leaves before its split, whose words start
 *  at `words` in `text` and which ends at `cut`, then `closing`, the marks' closing delimiters the
 *  key writes there. The words that went on past the split, or a hard break that ended the line,
 *  read as words with it, but what stays can read as block syntax: under a paragraph's line, `-`
 *  or `==` underlines a heading, `#`, `***` or `>` opens a block that interrupts the paragraph,
 *  and `-|-`, `:-|-:` or `|-|-|` makes a line above it that holds a `|` a table's header; on a
 *  marker line, `#` makes the item a heading, `-` opens an item in it and `- ---` is a thematic
 *  break. Where a backslash before the line's words, or before a number's `.` or `)`, changes the
 *  blocks GFM reads in the text up to the line's end as the key writes it, judged with the lines
 *  before the line and with GFM's tables (`escapeChangesBlocks`), the backslash goes there, as the
 *  editor's writer escapes a line that would read otherwise (`lineReadsAsText` in
 *  `packages/envoy/internal/dispatch/pmdoc/escape.go`). Undefined where the line reads as words,
 *  as where its words before `cut` open with none of the characters that open a block. */
function leftLineEscape(
  text: string,
  words: number,
  cut: number,
  closing: string
): number | undefined {
  const line = text.slice(words, cut);
  if (!/^[-+*#=_>`~<|:\d]/.test(line)) return undefined;
  const at = words + (/^\d+(?=[.)])/.exec(line)?.[0].length ?? 0);
  return escapeChangesBlocks(`${text.slice(0, cut)}${closing}`, at) ? at : undefined;
}

/** The fence a code span whose code, as written between its delimiters, is `code` takes where it
 *  opens a new item's words with a fence of three or more backticks and closes on a later line,
 *  where CommonMark reads that fence and the rest of its line as the opening of fenced code: the
 *  shorter of one and two backticks that no run of backticks in the code is as long as, so GFM
 *  reads the same span with the same code, and no fence opens there. It is the editor's own
 *  fence, one backtick longer than the code's longest run (`inlineCodeFence` in
 *  `packages/envoy/internal/dispatch/pmdoc/render_inline.go`), wherever that one is no longer
 *  than two. Undefined where the code holds runs of both one and two backticks, which no shorter
 *  fence passes over. */
function shortCodeFence(code: string): string | undefined {
  const runs = new Set(code.match(/`+/g)?.map((run) => run.length));
  return ["`", "``"].find((fence) => !runs.has(fence.length));
}

/** A code span among an item's words: where its source starts and ends in the box's text, the
 *  length of its fence, the run of backticks at each end (`run`), and the code GFM reads
 *  (`value`). */
interface CodeSpan {
  readonly start: number;
  readonly end: number;
  readonly run: number;
  readonly value: string;
}

/** The code span among the words `nodes`, or inside their marks, that opens at `at` in `text`, if
 *  any; none where its end has no place in the source. */
function codeSpanAt(text: string, nodes: readonly Inline[], at: number): CodeSpan | undefined {
  for (const node of nodes) {
    if (node.type === "inlineCode" && node.position?.start.offset === at) {
      const end = node.position?.end.offset;
      if (end === undefined) return undefined;
      const run = /^`*/.exec(text.slice(at, end))?.[0].length ?? 0;
      return { end, run, start: at, value: node.value };
    }
    const inner = "children" in node ? codeSpanAt(text, node.children, at) : undefined;
    if (inner !== undefined) return inner;
  }
  return undefined;
}

/** Where `at`, a place in the source of the code span `span`, stands in the code GFM reads
 *  (`value`): that code's lines (`lines`), the one that holds the place (`line`) and how far
 *  into it (`at`), with the space (`pad`) CommonMark strips from each end of the code where it
 *  holds a space or a line ending at both ends and is not all of them (`stripsSpace`). Each line
 *  of the code is a line of the span's source less what its containers, its quotes and its
 *  item's content column, take from its start, and every column past them is code; the code's
 *  first and last lines lose what CommonMark strips too. So a place stands as far from the end of
 *  its line in the code as from the end of that line in the source, or from the end of the code
 *  on the span's last line, which holds the same characters, tabs included. A place at or before
 *  the end of the opening fence stands at the code's start. */
function codePlace(text: string, span: CodeSpan, at: number) {
  const { end, run, start } = span;
  const own = text.slice(start + run, end - run);
  const pad = stripsSpace(own) ? " " : "";
  const lines = span.value.split(/\r?\n/);
  if (at <= start + run) return { at: 0, line: 0, lines, pad };
  // A line ending that CommonMark strips from the code's start opens none of its lines.
  const stripped = pad !== "" && /^\r?\n/.test(own) ? 1 : 0;
  const line = text.slice(start + run, at).split("\n").length - 1 - stripped;
  const lineEnd = Math.min(lineEndAt(text, at), end - run - pad.length);
  return { at: Math.max(0, (lines[line] ?? "").length - (lineEnd - at)), line, lines, pad };
}

/** How the newline key writes the code span `span`, whose fence of three or more backticks would
 *  open fenced code at the start of the new item's words, as where the span closes on a later
 *  line, from `from` on: the span's start, where it opens those words, or a place in its code, on
 *  any of its lines, where the key splits it and it opens again there with `fence`. Where a
 *  shorter fence fits (`shortCodeFence`), both delimiters take it, the opening one in the source
 *  only where the span starts at `from`. Where none does, the span keeps its fence, and its code
 *  from `from` on, as GFM reads it (`codePlace`), goes on the new item's first line with the
 *  closing delimiter: each line ending in it becomes the one space GFM reads it as, and each
 *  column of a later line past its containers' stays, so GFM reads the same code, which is the
 *  editor's; that line holds the closing fence, and a fence whose line holds another backtick
 *  opens no fenced code. A space goes at each end of the code where CommonMark strips one from
 *  each end of the span's own. `edits` are the edits of the source from `from` on, in order. */
function newItemCodeSpan(
  text: string,
  span: CodeSpan,
  from: number
): { readonly fence: string; readonly edits: readonly SourceEdit[] } {
  const { end, run, start } = span;
  const closer = end - run;
  const codeStart = Math.max(from, start + run);
  const short = shortCodeFence(text.slice(codeStart, closer));
  if (short !== undefined) {
    const closing = { end, start: closer, text: short };
    const edits = from === start ? [{ end: start + run, start, text: short }, closing] : [closing];
    return { edits, fence: short };
  }
  const fence = text.slice(start, start + run);
  const { at, line, lines, pad } = codePlace(text, span, from);
  const code = [(lines[line] ?? "").slice(at), ...lines.slice(line + 1)].join(" ");
  const lead = from === start ? pad : "";
  return { edits: [{ end, start: codeStart, text: `${lead}${code}${pad}${fence}` }], fence };
}

/** The escape of the line after the one that ends at `lineEnd`, where the newline key at the end
 *  of that line puts a new marker line with no words: `token`, at the indent of the item whose
 *  marker `head` reads inside `quotes` quotes. That later line goes on with the paragraph the key
 *  splits, so it is the first line of the new item's paragraph, whose content column is one past
 *  the new marker. Where the line lacks a quote or stands left of the item's content column, it
 *  moves to that column, and anywhere else it stays, `shift` columns further
 *  (`shiftLaterLines`). Less than four columns past the new item's content column, GFM reads
 *  block syntax at its start as the new item's, where it read words that go on with a paragraph:
 *  `2. b`, which goes on with `- a`, opens a list numbered from 2, so a backslash goes before it
 *  (`blockSyntaxEscape`). Four or more columns past it, the line would be indented code, so it
 *  goes at the new item's content column instead, after its quotes, with that backslash where its
 *  words need one, and `line`, where it starts, tells `shiftLaterLines` to leave it. CommonMark
 *  drops a paragraph line's leading spaces and tabs, so its own indent is no word, in the box's
 *  text or in the editor's, and the line keeps every word it had. Where the line's words open
 *  with a code span of the paragraph's words `nodes` whose fence would open fenced code there, as
 *  where it closes on a later line, no backslash goes in: the span is written as at the start of
 *  the new item's words on its marker line, so GFM reads the editor's code span there
 *  (`newItemCodeSpan`). `edits` are in order; undefined where the line reads as words as it
 *  stands. */
function continuationEscape(
  text: string,
  head: ListMarker,
  width: number,
  shift: number,
  quotes: number,
  lineEnd: number,
  nodes: readonly Inline[]
): { readonly edits: readonly SourceEdit[]; readonly line?: number } | undefined {
  const at = text.indexOf("\n", lineEnd) + 1;
  const source = sourceLine(text, at);
  const indent = lineView(source, quotes);
  const wordsAt = source.contentStart;
  const inWords = blockSyntaxEscape(text.slice(wordsAt, source.end));
  const span = inWords === undefined ? undefined : codeSpanAt(text, nodes, wordsAt);
  const escapeEdits =
    span !== undefined
      ? newItemCodeSpan(text, span, wordsAt).edits
      : inWords === undefined
        ? []
        : [{ end: wordsAt + inWords, start: wordsAt + inWords, text: "\\" }];
  // The new item's content column, one past its marker on a line that holds no words.
  const itemColumn = head.indent + width;
  if (
    indent.quotes < quotes ||
    indent.indent < contentIndent(head) ||
    indent.indent + shift < itemColumn + 4
  ) {
    return escapeEdits.length === 0 ? undefined : { edits: escapeEdits };
  }
  const placed: SourceEdit[] = [];
  // A paragraph's leading blanks may span both item indentation and a text-level prefix.
  writeLine(source, itemColumn - indent.indent, source.contentStart, placed);
  return { edits: [...placed, ...escapeEdits], line: at };
}

/** The item the newline key acts on with the caret at `caret`, as `caretLineItem` reads it, with
 *  where its marker line starts (`start`), the block of its words that holds the caret's line
 *  (`paragraph`) and that block's words (`nodes`), and where the caret stands in them (`offset`).
 *  On the item's own line, a caret before its words stands at their start (`itemPlace`). Where
 *  that line holds none of the item's words, a task's box aside, and the item's first paragraph
 *  opens on a later line (`openingWords`), every caret on it stands at the start of that
 *  paragraph, where the editor's caret enters the item, and the key acts as it does there. On a
 *  later line of one of its paragraphs, lazy or indented, a line that only looks like a marker
 *  included, and on the first line of its first paragraph where its marker line holds nothing
 *  after the marker (`continuedLine`), the caret stands in that paragraph's words, as the Proof
 *  editor's does: the editor holds the line break, with the quotes and indent after it, as one
 *  space of the words, so a caret in those quotes and indent stands at the start of the line's
 *  words. Undefined on any other line: on a line that is no list item line (`blockLines`), a line
 *  of a heading, a quote, a table or code inside the item, its marker line included where that
 *  block starts there. The key reads the whole text as the box reads it (`boxBlocks`), tables
 *  included, so a line of markers alone under an item's words holds the empty items the box reads
 *  there, and each item stands in the item the box puts it in and ends where the box ends it.
 *  `tree` is that reading. */
function newlineItem(text: string, caret: number) {
  const caretLine = lineStart(text, caret);
  const candidate = markerLine(text, caretLine);
  const tree = boxBlocks(text);
  if (blockLines(text, tree).has(caretLine)) return undefined;
  const continued = continuedLine(text, caretLine, tree, true);
  if (continued !== undefined) {
    const own = ownLineItem(text, continued.item, tree);
    const { words } = continued;
    if (own === undefined || words.type !== "paragraph") return undefined;
    const offset = Math.max(caret, sourceLine(text, caretLine).contentStart);
    return {
      ...own,
      nodes: words.children,
      offset,
      paragraph: words,
      tree,
    };
  }
  if (candidate === undefined || caret > candidate.end) return undefined;
  const located = caretLineItem(text, caretLine, caret, tree);
  if (located === undefined) return undefined;
  const opening = openingWords(text, located.found.item, located.head);
  if (opening !== undefined) return newlineItem(text, opening);
  const offset = itemPlace(text, located.head, caret);
  const paragraph = located.found.item.children[0];
  return { ...located, offset, paragraph, start: caretLine, tree };
}

/** Where the GFM table among the blocks `nodes`, read through their lists, items and quotes, that
 *  holds the line that starts at `line` in `text` as one of its rows, its header row, its
 *  delimiter row or a body row, starts: where the line of its header row starts. Undefined where
 *  no table holds that line. */
function tableAt(text: string, nodes: readonly Block[], line: number): number | undefined {
  for (const node of nodes) {
    if (node.type === "list" || node.type === "listItem" || node.type === "blockquote") {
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
 *  cells stood above it before the key. None where `from` is 0, which no line under another
 *  starts at. */
function rowsOutsideTables(
  text: string,
  nodes: readonly Block[],
  from: number,
  to: number
): number[] {
  const rows: number[] = [];
  for (let at = from; at > 0 && at <= to; at = text.indexOf("\n", at) + 1) {
    const header = tableAt(text, nodes, at);
    if (header !== undefined && header !== at) continue;
    rows.push(sourceLine(text, at).contentStart);
  }
  return rows;
}

/** Where the run of lines that `paragraph`, a block of `item` that ends at `end`, opens with no
 *  blank line between ends: past a table GFM reads right under its last line, whose header row
 *  stood right under the paragraph's words and can then stand under the new item's first line
 *  (`rowsOutsideTables`), or at `end`. */
function wordsRunEnd(item: Item, paragraph: Block | undefined, end: number): number {
  if (paragraph?.type !== "paragraph" || paragraph.position === undefined) return end;
  const blocks: readonly Block[] = item.children;
  const below = blocks[blocks.indexOf(paragraph) + 1];
  return below?.type === "table" && below.position?.start.line === paragraph.position.end.line + 1
    ? (below.position.end.offset ?? end)
    : end;
}

/** An empty marker that the newline key leaves on the line it splits, or writes on the new item's
 *  line (`emptyMarkerEdit`): where it starts in the text the key writes (`at`) and its length
 *  (`token`); the split item as the box reads it (`found`), whose holder the box's reading of a
 *  chain of empty items must put the marker's item in, and where that item's marker stood before
 *  the key (`split`); and the quotes the marker's line goes on with from earlier lines
 *  (`lineQuotes`). */
interface EmptyMarker {
  readonly at: number;
  readonly token: number;
  readonly found: Located;
  readonly split: number;
  readonly lineQuotes: number;
}

/** `edits`, in order of `start` and apart, with `put` written where the text they write holds
 *  `at`: as an edit of its own where that text keeps the text before them, also right before an
 *  edit that starts there, and anywhere else inside the text of the edit that writes `at`. */
function putAt(edits: readonly SourceEdit[], at: number, put: string): SourceEdit[] {
  let shift = 0;
  for (const [index, edit] of edits.entries()) {
    const from = edit.start + shift;
    if (at <= from) {
      const own = { end: at - shift, start: at - shift, text: put };
      return [...edits.slice(0, index), own, ...edits.slice(index)];
    }
    if (at < from + edit.text.length) {
      const text = `${edit.text.slice(0, at - from)}${put}${edit.text.slice(at - from)}`;
      return [...edits.slice(0, index), { ...edit, text }, ...edits.slice(index + 1)];
    }
    shift += edit.text.length - (edit.end - edit.start);
  }
  return [...edits, { end: at - shift, start: at - shift, text: put }];
}

/** The newline key's `edit`, made of `edits` in order of `start` and apart, where it leaves or
 *  writes the empty marker `marker`, with the caret at `caret` before the key. Dispatch's readers
 *  decide first, in the whole text the key writes (`readerBlocks`): they must read that marker as
 *  an item at its place, as deep, in as many quotes and in the same item as they read the split
 *  item before the key, or, where they read no item at its marker, in a list right in the item or
 *  quote that holds that marker for them (`intendedPlace`). Where they read it so, the key writes
 *  `edit`. Where they do not, as where they read it as words after a paragraph or a definition,
 *  which they hold open across the containers its line opens, or as a heading's underline, a
 *  blank line inside the quotes the line goes on with goes before the marker's line, where they
 *  then read the marker so and every block outside the split item reads as before the key
 *  (`keepsOtherBlocks`). Where the box holds the marker in an empty item of a chain under an
 *  item's words that they read as words (`chainHolder`), that blank line goes before the chain
 *  item's line instead, where the box reads one and the editor writes one before such an empty
 *  item: one before the marker's own line would end that empty item and move the marker and the
 *  items after it out of it. There they must read the chain item and each item in it as the box
 *  does, and the box must keep every item at its depth and read exactly one more
 *  (`keepsChainItems`). Only where neither form reads so, and the box's own reading of a chain of
 *  empty items under an item's words (`isEmptyItemChain`) holds the marker, on its own line or in
 *  the item it stands in, does that reading decide (`boxBlocks`), as difference (2) of R7 lets it.
 *  Indented code that remains open cannot become an empty item. */
function emptyMarkerEdit(
  text: string,
  edits: readonly SourceEdit[],
  edit: NewlineEdit,
  caret: number,
  marker: EmptyMarker
): NewlineEdit {
  const { at, found, token } = marker;
  const written = `${text.slice(0, edit.start)}${edit.text}${text.slice(edit.end)}`;
  const original = intendedPlace(text, readerBlocks(text), marker.split);
  if (intendedItem(written, readerBlocks(written), at, token, original, original.parent)) {
    return edit;
  }
  const held = chainHolder(text, found);
  const line = lineStart(written, at);
  const blankAt = held === undefined ? line : lineStart(written, held);
  const quotes = held === undefined ? marker.lineQuotes : found.quotes;
  const view = lineView(sourceLine(written, blankAt), quotes);
  const blank = quotedBlankLine(written, blankAt, view);
  const after = (offset: number) => (offset < blankAt ? offset : offset + blank.length);
  const spaced = putAt(edits, blankAt, blank);
  if (keepsOtherBlocks(text, spaced, marker.split)) {
    const joined = joinEdits(text, spaced[0].start, spaced[spaced.length - 1].end, spaced);
    const blanked = `${text.slice(0, joined.start)}${joined.replacement}${text.slice(joined.end)}`;
    const moved = original.parent === undefined ? undefined : after(original.parent);
    const reads =
      held === undefined
        ? intendedItem(blanked, readerBlocks(blanked), after(at), token, original, moved)
        : intendedItem(blanked, boxBlocks(blanked), after(at), token, found, after(held));
    if (reads !== undefined && (held === undefined || keepsChainItems(text, spaced, held))) {
      return {
        caret: after(edit.caret),
        end: joined.end,
        start: joined.start,
        text: joined.replacement,
      };
    }
  }
  const parent = found.parent?.position?.start.offset;
  const chained = intendedItem(written, boxBlocks(written), at, token, found, parent);
  if (chainHolds(written, line, chained)) return edit;
  return { caret, end: caret, start: caret, text: "" };
}

/** What the newline key does with the caret on a list item's line, its own or a later line of one
 *  of its paragraphs, lazy or indented (`newlineItem`), as the Proof editor's Enter does at the
 *  same place, where the editor has no place before the item's words (`itemPlace`), nor in a later
 *  line's quotes and indent, and none in the blanks after them, and where a caret inside a
 *  construct the list keys keep whole stands at its nearer edge, or before it where it goes on past
 *  the caret's line (`unitEdge`). The item is the one whose words the caret stands in, an inner
 *  item where markers share its marker line (`caretLineItem`). It splits the item: the next item of
 *  its list, with the item's indent and kind of marker, takes what follows the caret and every
 *  later line the item held. A numbered item counts on. After a task's words, or inside them, the
 *  new item gets an empty box. Inside marked words, each mark the caret stands in closes before
 *  the new line and opens again after the new marker (`splitMarks`); outside a code span, which
 *  keeps its blanks, the marks close before GFM's Unicode whitespace before the caret and open
 *  again after it after the caret. That whitespace starts the new item's words, after a task's new
 *  box, and the caret ends before it. After a plain marker, leading spaces and tabs stay where
 *  the parser reads them as wider padding; where they would instead open code, they go. Later
 *  blocks move by the resulting parsed content column. Where no whitespace comes first, the caret
 *  ends past the opening delimiters of the new item's marks (`afterOpeners`), so the words typed
 *  there take those marks, as in the editor, but
 *  before a code span's, which the editor does not extend to words typed before it. On a later
 *  line, a caret at the start of its words stands after the line break the editor holds as a
 *  space, and the split takes the place of that line break, the whitespace before it and a hard
 *  break there, where the words before it end, as at the end of their line (`closingPlace`), so no
 *  line of nothing but blanks stays in the item. Where those words open the item's first paragraph
 *  after a marker line that holds none of them, every caret on that marker line stands there too
 *  (`newlineItem`): the item keeps its marker line, empty, and the new item takes the words on its
 *  own marker line, as the editor's Enter at the start of those words leaves them; a task's box
 *  alone on the marker line goes with them, and the item left is a plain empty item, with no box,
 *  as the editor stores it, where GFM would read a box alone as the item's words. A code span
 *  keeps that line break, but for one whose closing delimiter of three or more backticks would
 *  open fenced code there, first on the caret's line less than four columns past the item's
 *  content column: its code before the caret ends with the space GFM reads the line break as,
 *  then the columns of the caret's line past its containers' before the caret, which are code
 *  too, right before that delimiter on the line
 *  before. Where the line the split leaves would read as block syntax once the words after the
 *  caret are gone, as `-` under a paragraph's line, which underlines a heading, `-|-` under a
 *  line that holds a `|`, which makes the two a table, or `#` after a marker, a backslash goes
 *  before its words, judged with the lines before it (`leftLineEscape`). Under the new item's
 *  first line, the words after the caret, the paragraph's next line can read as a table's
 *  delimiter row where under the whole line, which held more cells, it read as none, as `-|-`
 *  under `x | y`, the end of `a | x | y`, also where that line was the header row of a table under
 *  the paragraph before the key, as the first `-|-` of `-|-` / `-|-`. So can
 *  a later line of the paragraph at the end of the split's line, where the paragraph's lazy lines
 *  move to the new item's content column and GFM can read two of them as a table, which it reads
 *  in no lazy lines, as `x | y` and `-|-` under `- a | b | c`. A backslash goes before the first
 *  character of each such row, judged in the text as the key writes it, so GFM reads the new
 *  item's words as a paragraph, as the editor holds them. At the start of the marker line's
 *  words, the new item takes all of them, a task's box with them, and the item left before the
 *  caret gets an unchecked box and one space, but where the box stood alone on the line. Where the
 *  line that item leaves holds nothing after its marker, as where markers share the line, and
 *  Dispatch's readers would read that empty marker as words, as right after a paragraph or a
 *  definition, which an item with nothing after its marker cannot interrupt, a blank line goes
 *  before it, or before the line of the empty chain item that holds it (`emptyMarkerEdit`); where
 *  it ends with three or more markers of one
 *  bullet, which CommonMark reads as a thematic break, the list takes the other bullet on that
 *  line, on the new marker and on each later item (`otherBullet`), so GFM reads the editor's
 *  items. The caret ends at the start of the words the new item takes, past their marks' opening
 *  delimiters. At the end of the words the new item's marker line holds none, Dispatch's readers
 *  read its marker as an item where they read the split item, or in the item or quote that holds
 *  its marker where they read none there (`emptyMarkerEdit`), and the caret ends
 *  at its end; a backslash hard break that ends the line goes, with the whitespace before it, as
 *  the editor's new item starts with the break, which GFM reads as no words, and what the line
 *  then keeps stays words (`leftLineEscape`). A mark that goes on past the line closes at the end
 *  of its words there and opens again where the new item's words start, on the next line. A link
 *  closes and opens beside any whitespace, so there it keeps the Unicode whitespace that ends its
 *  words on the line, as the editor's link does, and opens again at its next character that is no
 *  space or tab. Where only spaces and tabs, which CommonMark drops at a line's end, stand before
 *  the caret in the link's words, the editor's caret stands before the link, and the key splits
 *  there; where only spaces, tabs and the line break stand after it, which the editor holds as one
 *  space of the link's words, the new item holds the link over one space, and the caret ends
 *  before it. Where a hard break ends the line there, the editor's new item holds the break alone,
 *  which GFM reads as no words: the link's words end at the caret and the new item starts after
 *  the link (`endWordsAt`). A caret in the closing delimiter of a mark that goes on past the line,
 *  as a link whose title or destination does, stands after the mark (`splitMarks`), on the line
 *  it ends on: the split is on that line, so the mark stays whole in the item. On a blank marker
 *  line, nothing after the marker but maybe a task's box, `[ ]` or `[x]`, of an item that holds
 *  more but no words on the next line, the new item goes above the kept content. A task leaves
 *  an unchecked empty task above its kept box, with a space after each box where none followed
 *  it. The caret stays after the kept box: Markdown cannot write the editor's task with an
 *  empty first paragraph before its later paragraph, so that box and its blank lines stay as
 *  written until words typed after it make it the task the editor holds. `[X]`
 *  there asks for no task (`taskFromBox`): GFM and the editor read it as the item's words, which
 *  the key splits as any others. Right after a task's box
 *  that words follow, as in `[x]Zed`, which GFM reads as words, the editor's Enter makes the item
 *  the task the box asks for, so the key puts in the space after which GFM reads a task's words.
 *  The lines the item reads lazily right after its marker line,
 *  which can fall out of the list after a new marker line with no words, move to the
 *  new item's content column inside its quotes (`shiftLaterLines`). Later lines move by the
 *  difference between the new and old content columns, so a wider number moves them right and
 *  narrower marker padding moves them left. Where blank lines
 *  follow the item's marker line and the item goes on after them, a new marker line with no
 *  words goes after them, right before that content. A task's new box keeps an empty first
 *  paragraph, with a blank line between the box and that content. Where that content is a sublist
 *  whose first item cannot interrupt a paragraph (`newItemPlace`), an empty item or one numbered
 *  other than 1, the new marker line instead takes that item's marker, in place of the blank
 *  lines, right after the new marker and its one space, at the new item's content
 *  column, as in `- - `, which is how the editor writes an item that opens with a sublist, and the
 *  caret ends before that marker, where words typed go on the new item's line and that marker moves
 *  under them (`listTypingEdit`). Each item of the sublist moves to that column with its lines, as
 *  Shift+Tab moves the items it adopts, so the sublist keeps its items and theirs, wherever each
 *  was written, and the blocks after it stay where they are but for a wider number's move, at the
 *  new item's content column, so they stay in the new item.
 *  After a task, whose new item gets an empty box, that box would make the marker after it words,
 *  so there the new marker line, with its box, goes right after the item's line and the blank
 *  lines stay after it: the box gives the new item content, so the item goes on past the blank
 *  lines and holds the sublist, and the words typed after the box are the task's, as in the
 *  editor. So does the new marker line of any item where CommonMark reads no list there, as where
 *  the marker stands in code.
 *  Where marks close before the caret, an unescaped backslash that ends their words gets a second
 *  one, so it escapes no closing delimiter, but one right before the end of a line the paragraph
 *  goes on past, a hard break, goes, with the whitespace before it (`loneBackslashEnds`). At the
 *  end of the paragraph's last line a backslash is no hard break but a word, which stays
 *  (`closingPlace`).
 *  Where the words the new item's content opens with, after the caret on its line or on the line
 *  after it that goes on with the paragraph the key splits at the line's end, would open a
 *  block there, a list, a heading, a quote, a thematic break, code, HTML, a directive or a
 *  task's box, where they were words, a backslash escapes their first character, or a number's
 *  `.` or `)`, as the editor's writer escapes the start of a paragraph's line, and the caret ends
 *  before it (`blockSyntaxEscape`); where that later line stands four or more columns past
 *  the new item's content column, which reads as code, it goes at that column, its indent, which
 *  is no word, dropped (`continuationEscape`). Where the words after the caret, or on that later
 *  line, open with a code span, one that starts there or the split one, which opens again there,
 *  whose fence of three or more backticks would open fenced code, as where the span closes on a
 *  later line, no backslash goes in: both of the span's delimiters take a fence of one or two
 *  backticks instead, one that no run of backticks in its code matches, or, where its code holds
 *  runs of both, the span keeps its fence and its code goes on the new item's first line as GFM
 *  reads it, each line ending in it written as one space and each column of a later line past
 *  its containers' kept, so GFM reads the editor's code span there (`newItemCodeSpan`).
 *  An empty item, one that holds nothing beyond its marker line, is `emptyItemEdit`'s, and so is
 *  the last item of a sublist whose marker line holds nothing after its marker and that opens with
 *  a sublist, where its parent holds nothing after its own sublist. A list item
 *  line is a line of the item's own paragraph only: undefined on a line of a heading, a quote, a
 *  table or code inside the item, its marker line included where that block starts there, as
 *  `- # Title`, `- > a b`, `- ```js` or `- | a | b |` (`blockLines`): there the newline is the
 *  browser's own, as outside a list. Undefined too after item 999999999, the largest number
 *  CommonMark reads, and where the split of a mark, with more than spaces and tabs after the
 *  caret on its line, would leave the mark nothing but blanks on one side: there the newline is
 *  the browser's own, whose line break leaves no blank line in the mark. */
function newlineEdit(text: string, caret: number): NewlineEdit | undefined {
  const located = newlineItem(text, caret);
  if (located === undefined) return undefined;
  const { found, head, lead, nodes, offset, paragraph, start, tree } = located;
  const end = blockEnd(text, found.item);
  if (end === undefined) return undefined;
  const heldList =
    paragraph?.type === "list" &&
    found.parent !== undefined &&
    found.list.children.at(-1) === found.item &&
    found.after.length === 0;
  if (head.empty && (end <= head.end || heldList)) {
    return emptyItemEdit(text, start, caret, found, head);
  }
  const words = head.at + head.token.length + head.padding.length;
  // A task's box, `[ ]` or `[x]`, with words right after it, as in `[x]Zed`, as plain text: the
  // paragraph opens with a text node that starts with it, while a box that opens a link, as in
  // `[x](a)`, is the link's words. GFM reads it as words, and right after it the editor's Enter
  // makes the item the task the box asks for, with the words after the box as its own, rather than
  // split it (`taskFromBox` in the Proof editor), so the key puts in the space after which GFM
  // reads a task's words, and the caret goes after it, where the editor's caret stands. `[X]` asks
  // for none there, so the key splits the words, as anywhere else.
  const firstNode = nodes[0];
  const firstStart = firstNode?.position?.start.offset;
  const asksTask =
    firstNode?.type === "text" &&
    firstStart !== undefined &&
    firstStart === words &&
    /^\[[ x]\][^ \t]/.test(text.slice(words, head.end));
  if (asksTask && offset === words + 3) {
    return { caret: words + 4, end: words + 3, start: words + 3, text: " " };
  }
  // Where the item's lines hold a `|`, the lines of the new item's words can read as a table's
  // rows after the key where they read as none before it (`rows`). Only such an item can hold a
  // table, which the box's reading of the text holds (`tree`).
  const table = text.slice(start, end).includes("|") ? tree : undefined;
  // After 999999999 the newline is the browser's own (`nextMarker`).
  const nextToken = nextMarker(head.token);
  if (nextToken === undefined) return undefined;
  let token = nextToken;
  const { marks, place } = splitMarks(
    text,
    nodes,
    unitEdge(text, nodes, offset, lineEndAt(text, offset))
  );
  // Where the item's words open on the line after its marker line, past a task's box alone on that
  // line, `[X]` included, which GFM reads as a checked task's box there, as the editor does
  // (`openingWords`).
  const opening = openingWords(text, found.item, head);
  // The caret stands on a marker line that holds nothing after the marker but maybe a task's box,
  // `[ ]` or `[x]` (`empty`), of an item that holds more, but no words that open on a later line:
  // where it holds such words, the caret stands at their start (`newlineItem`), and the split is in
  // them, as anywhere else in an item's words.
  const blankMarkerLine = head.empty && place <= head.end;
  // A task's box, with the blanks after it (`markerLineBox`). The item above a kept box is an
  // unchecked task too, so typing there must retain its task state. `[X]` alone before no words
  // on the next line is the item's words, as the editor holds them (`empty`).
  const box = markerLineBox(text, head, opening !== undefined);
  // Where the item's words start, after a task's box.
  const boxEnd = words + (box?.length ?? 0);
  // Where a task's box stands alone on its marker line and the words open on the next line
  // (`opening`), a split at their start takes the box with them to the new item, and the line
  // left is a plain empty item (`emptied`).
  const movesBox = box !== undefined && place === opening;
  const inner = marks.at(-1);
  const closers = marks
    .map((mark) => mark.close)
    .reverse()
    .join("");
  const openers = marks.map((mark) => mark.open).join("");
  // The split stands on the line that holds its place: the caret's line, or, for a caret in the
  // closing delimiter of a mark that goes on past that line, as a link's title or destination on
  // the next line, the line where the mark ends, so the mark stays whole in the item.
  const lineEnd = lineEndAt(text, place);
  const atEnd = /^[ \t]*$/.test(text.slice(place, lineEnd));
  const emptyBox =
    box === undefined ? "" : atEnd || place <= boxEnd ? "[ ] " : `[ ]${box.slice(3) || " "}`;
  // Whether the words the key splits, a paragraph's or a heading's, go on past the split's line:
  // a backslash right before the line's end is a hard break only there, as in a heading underlined
  // on a later line, and a word at the end of their last line (`closingPlace`).
  const wordsEnd =
    paragraph?.type === "paragraph" || paragraph?.type === "heading"
      ? paragraph.position?.end.offset
      : undefined;
  const paragraphEnd = wordsEnd ?? lineEnd;
  const goesOn = paragraphEnd > lineEnd;
  const breakEnd = goesOn ? lineEnd : undefined;
  const runEnd = wordsRunEnd(found.item, paragraph, paragraphEnd);
  // Where the split leaves the marker line nothing after its marker that it held before: at the
  // start of its words, where it holds no box, or where a task's box alone on it goes on to the
  // new item with words that open on the next line (`movesBox`).
  // The line left is then a plain empty item with no box, as the editor stores the item it leaves,
  // where GFM would read a box alone as the item's words, and Dispatch's readers must read it as
  // that item (`emptyMarkerEdit`); where it ends with three or more markers of one bullet, which
  // CommonMark reads as a thematic break, the list takes the other bullet on that line, on the new
  // marker and on each later item (`otherBullet`).
  const emptied = box === undefined ? !atEnd && place <= boxEnd : movesBox;
  const bullet = emptied ? otherBullet(text, start, head) : undefined;
  if (bullet !== undefined) token = bullet;
  // A marker holding words keeps the reader's content column; an empty marker takes one space.
  const padding = " ".repeat(atEnd ? 1 : Math.max(1, head.width - token.length));
  const finish = (edit: NewlineEdit | undefined): NewlineEdit | undefined => {
    if (edit === undefined) return edit;
    if (atEnd && !keepsLaterBlocks(text, [edit], head.at)) {
      return { caret, end: caret, start: caret, text: "" };
    }
    return edit;
  };
  const newMarker = `\n${lead}${token}${padding}`;
  const oldWidth = head.width;
  const newHead = newMarkerReading(text, head, lead, token, padding);
  const newWidth = newHead.width;
  let writtenWidth = newWidth;
  const edits: SourceEdit[] = [];
  // The edits of the line the split leaves before its marker's end, which come first.
  if (bullet !== undefined) {
    edits.push({ end: head.at + head.token.length, start: head.at, text: bullet });
  }
  const leading = edits.length;
  // Where the words of the line that holds `at` start: after the marker on the marker line, after
  // the quotes and indent on a later line.
  const lineWordsAt = (at: number) => {
    const from = lineStart(text, at);
    if (from === start) return words;
    return Math.min(at, sourceLine(text, from).contentStart);
  };
  // Where the new marker line has taken the first marker of a sublist, where that sublist ends:
  // the item's later lines are those after it.
  let joinedEnd: number | undefined;
  // Where the line after the split's line starts, where its escape writes its indent too
  // (`continuationEscape`): the item's later lines are those after it.
  let placedLine: number | undefined;
  // Where the split mark opens again on a later line.
  let reopen: number | undefined;
  // Where the words start on each line of the paragraph under the new item's first line that no
  // table held as a row under its header before the key (`rowsOutsideTables`): such a line can
  // read as a table's delimiter row after it.
  let rows: readonly number[] = [];
  // The escape of the words the new item's content opens with, which GFM would read as block
  // syntax there (`blockSyntaxEscape`, `continuationEscape`), or how a code span they open with is
  // written so that its fence opens no fenced code there (`newItemCodeSpan`).
  const escapes: SourceEdit[] = [];
  let lineCaret: number;
  let newEmptyMarkerAt: number | undefined;
  if (blankMarkerLine && box !== undefined) {
    // A task's box alone on its marker line before later content of its item (difference (3)):
    // the new unchecked task goes above it, its marker with one space as any new empty marker
    // has, and the person's line keeps its padding and box under it, so its content column and
    // the lines after it stay. Only a number that gains a digit takes the padding that keeps the
    // column.
    const tokenEnd = head.at + head.token.length;
    const kept = text.slice(tokenEnd, words);
    const keepsPadding = newMarkerReading(text, head, lead, token, kept).width === oldWidth;
    if (keepsPadding) writtenWidth = oldWidth;
    const above = ` ${emptyBox}\n${lead}${token}${keepsPadding ? kept : padding}`;
    edits.push({ end: words, start: tokenEnd, text: above });
    const spaced = needsSpaceAt(text, head, head.end);
    if (spaced) edits.push({ end: head.end, start: head.end, text: " " });
    lineCaret = head.end + above.length - kept.length + (spaced ? 1 : 0);
  } else if (atEnd) {
    let closed = 0;
    // Where a hard break that ended the line went, and the line the key leaves, which ends there
    // and then the marks' closing delimiters (`leftLineEscape`).
    let broken: { readonly at: number; readonly closing: string } | undefined;
    if (inner !== undefined) {
      const {
        backslash,
        cut,
        end: start,
        hardBreak,
      } = closingPlace(text, nodes, inner.wordsStart, place, breakEnd, inner.flanking);
      // With no words of the mark before the caret but a hard break, the editor's caret stands
      // before the mark.
      if (start === inner.wordsStart) return newlineEdit(text, inner.start);
      // The mark opens again at its next words, after each line's quotes and indent, and after
      // the Unicode whitespace a flanking mark cannot open before.
      const next = wordsAfterLine(text, lineEnd, inner.flanking ? /^\s*/ : /^\r?/);
      if (next >= inner.wordsEnd) {
        // Only a link's words go on past the line with nothing but its line break, which the
        // editor holds as a space of the link's words, and its Enter leaves the new item the link
        // over that space. So the marks close at the end of the words, and the new marker line
        // takes the place of the line break, the blanks around it and the next line's quotes and
        // indent, with the marks open again over one space, right before the link's closing
        // delimiter, which starts at `next`: the link's words take in its line break, so its
        // `close` takes in that line's quotes and indent. The caret ends before that space, where
        // the words typed go in the link. A hard break there, a backslash or two spaces before the
        // line break, is no space: the editor's new item starts with the break (`endWordsAt`).
        if (hardBreak || /^ {2,}$/.test(text.slice(cut, lineEnd))) {
          return finish(endWordsAt(text, caret, start, backslash, next));
        }
        const close = `${text.slice(next, inner.end)}${closers.slice(inner.close.length)}`;
        const line = `${backslash}${close}${newMarker}${emptyBox}${openers} `;
        edits.push({ end: next, start, text: line });
        const shift = newWidth - oldWidth;
        shiftLaterLines(text, head, end, shift, found.quotes, edits, false, next);
        const joined = joinEdits(text, start, edits[edits.length - 1].end, edits);
        const linkCaret = start + line.length - 1;
        return finish({
          caret: linkCaret,
          end: joined.end,
          start: joined.start,
          text: joined.replacement,
        });
      }
      reopen = next;
      edits.push({ end: cut, start, text: `${backslash}${closers}` });
      closed = backslash.length + closers.length - (cut - start);
      if (hardBreak) broken = { at: start, closing: `${backslash}${closers}` };
    } else {
      // A hard break that ends the line's words, a backslash right before the end of a line the
      // paragraph goes on past, goes with the whitespace before it: the new marker line's line
      // break takes the place of its own, as the editor's new item starts with the break, which
      // GFM reads as no words.
      const closing = closingPlace(text, nodes, boxEnd, place, breakEnd, false);
      if (closing.hardBreak) {
        edits.push({ end: closing.cut, start: closing.end, text: "" });
        closed = closing.end - closing.cut;
        broken = { at: closing.end, closing: "" };
      }
    }
    // Without its hard break, what the line keeps can read as block syntax (`leftLineEscape`). The
    // backslash goes after the edits before the line's marker ends (`leading`).
    const escapeAt =
      broken === undefined
        ? undefined
        : leftLineEscape(text, lineWordsAt(broken.at), broken.at, broken.closing);
    if (escapeAt !== undefined) {
      edits.splice(leading, 0, { end: escapeAt, start: escapeAt, text: "\\" });
      closed += 1;
    }
    // An empty marker line splits where its words would start, before the later blocks.
    const { place: split, sublist } = blankMarkerLine
      ? { place: words, sublist: undefined }
      : newItemPlace(text, head, end, found.quotes, lineEnd);
    // Before a sublist whose first item cannot interrupt a paragraph (`newItemPlace`), and which
    // CommonMark reads as the item's list after its words (`sublistAt`), the new marker takes that
    // item's marker on its line, in place of the line break, the blank lines and that line's
    // quotes and indent, as the editor writes an item that opens with a sublist: right after the
    // new marker and its one space, at the new item's content column. Each item of the
    // sublist moves to that column, and its later lines as far as its content, as Shift+Tab moves
    // the items it adopts (`moveItem`), so items written further left or right stay in it; a lazy
    // line moves as far as its blanks allow and stays more of its paragraph. The blocks after the
    // sublist move by the new content column minus the old one's (`shiftLaterLines`), so they stay
    // in the new item. A task's new box would make the inner
    // marker words, so after a task the new marker line, box and all, goes right after the item's
    // line, before the blank lines, and the box keeps the item open past them.
    const list =
      sublist === undefined || box !== undefined ? undefined : sublistAt(found.item, sublist.at);
    const listEnd = list === undefined ? undefined : blockEnd(text, list);
    if (sublist !== undefined && list !== undefined && listEnd !== undefined) {
      edits.push({ end: sublist.at, start: split, text: newMarker });
      // The new item's content column, where each item of the sublist goes.
      const content = newHead.contentColumn;
      for (const [index, item] of list.children.entries()) {
        const itemHead = marker(text, item, found.quotes);
        const itemEnd = blockEnd(text, item);
        if (itemHead === undefined || itemEnd === undefined) return undefined;
        if (index === 0) {
          // The first item's marker follows the new marker on its line; its later lines move as
          // far as its content does.
          writeLine(sourceLine(text, itemHead.at), 0, itemHead.at, edits, itemHead.at);
          const moved = content + itemHead.width;
          const shift = moved - itemHead.contentColumn;
          shiftLines(text, itemHead.end, itemEnd, shift, itemDepth(text, itemHead), edits);
        } else {
          const indent = content - itemHead.baseColumn - (itemHead.needsQuoteSpace ? 1 : 0);
          const by = indent - itemHead.indent;
          moveItem(text, item, itemHead, by, itemHead.token, edits);
        }
      }
      joinedEnd = listEnd;
      // The caret ends right before the inner marker, at the start of the new item's words.
      lineCaret = split + closed + newMarker.length;
    } else {
      const markerLineAt = (blankMarkerLine ? head.end : split) + closed;
      const line = `${newMarker}${emptyBox}`;
      edits.push({ end: split, start: split, text: line });
      if (box === undefined) newEmptyMarkerAt = markerLineAt + 1 + lead.length;
      // A task's new box keeps an empty first paragraph. Where its marker goes after the blank
      // lines, keep a blank line after the box too, so words typed there cannot join the later
      // paragraph. The caret stays on the box's line, before this added blank line.
      if (box !== undefined && split > lineEnd) {
        const at = split + 1;
        edits.push({ end: at, start: at, text: quotedBlankLine(text, start, head) });
      }
      lineCaret = markerLineAt + line.length;
      // Where the paragraph the key splits goes on past the split's line (`goesOn`), the line
      // after it opens the new item's content (`continuationEscape`): not after a task's new box,
      // which the paragraph goes on after, nor where a split mark opens again before its words.
      if (
        reopen === undefined &&
        box === undefined &&
        !blankMarkerLine &&
        paragraph?.type === "paragraph" &&
        goesOn
      ) {
        const shift = newWidth - oldWidth;
        const continued = continuationEscape(
          text,
          head,
          newWidth,
          shift,
          found.quotes,
          lineEnd,
          nodes
        );
        if (continued !== undefined) {
          escapes.push(...continued.edits);
          placedLine = continued.line;
        }
      }
      // The paragraph's next line opens the new item's words, and its later lines go on under it,
      // its lazy lines moved to the new item's content column (`shiftLaterLines`), where GFM can
      // read a line under the new item's first line as a table's delimiter row though it read the
      // lazy lines as words.
      if (table !== undefined && goesOn) {
        const under = text.indexOf("\n", text.indexOf("\n", lineEnd) + 1) + 1;
        rows = rowsOutsideTables(text, table, under, runEnd);
      }
    }
  } else if (place <= boxEnd) {
    // The box goes on with the words, after the new marker, and the line left keeps the empty box,
    // but where the box stood alone on it (`emptied`).
    const line = `${emptied ? "" : emptyBox}${newMarker}`;
    edits.push({ end: words, start: words, text: line });
    lineCaret = boxEnd + line.length + afterOpeners(text, nodes, boxEnd) - boxEnd;
  } else {
    // The editor's caret stands before the blanks after it, at the start of the new item's
    // words, so the blanks go after the new marker, and after a task's new box, and the caret
    // ends before them. GFM's flanking rules use Unicode whitespace, unlike list padding, which
    // uses only spaces and tabs: micromark, which reads the box's text as the Proof editor does,
    // takes it as JavaScript's `\s` (`unicodeWhitespace`,
    // https://github.com/micromark/micromark/blob/main/packages/micromark-util-character/dev/index.js),
    // which `trimEnd` trims too. Non-code marks close before the whitespace before the caret and
    // reopen after the whitespace after it; a code span keeps it. After a task's new box all of
    // it is words and moves nothing. After a marker, leading spaces and tabs stay where the
    // parser reads them as wider padding, and later blocks move by that parsed column. Where
    // those blanks would instead open code, they go; Unicode whitespace stays as words before
    // the reopened marks. Each slice read here but the words before a line break the split takes
    // the place of (`breakAt`) lies on the split's line, so none holds a line break.
    let cut = place;
    // A backslash that ends the marks' words before the caret, which mid-line is one of the words
    // and no hard break, keeps a second one before the closing delimiters (`loneBackslashEnds`).
    let backslash = "";
    const blanks = inner?.code
      ? ""
      : ((inner === undefined ? /^[ \t]*/ : /^\s*/).exec(text.slice(place, lineEnd))?.[0] ?? "");
    const resume = place + blanks.length;
    // At the start of the words of a later line of the paragraph, the editor's caret stands after
    // the line break, which it holds as a space of the words, and the split leaves that space at
    // the end of the item's words. So the split stands where that line break is (`breakAt`): the
    // new marker line takes its place, with the quotes and indent after it and the whitespace
    // before it, and the words before it end, and their marks close, as at the end of their line,
    // where a hard break before it goes too (`closingPlace`). No line of nothing but blanks stays
    // in the item, which would part its paragraph. A code span keeps its blanks, its line break
    // among them, but for one whose closing delimiter of three or more backticks would open fenced
    // code first on the caret's line (`fences`): where that line lacks one of the item's quotes or
    // stands less than four columns past the item's content column, as fenced code can interrupt
    // a paragraph there. There too the split takes the place of the line break, and the code
    // before the caret ends with the space GFM reads that line break as, then the columns of the
    // caret's line past its containers' before the caret, which are code too (`codePlace`), right
    // before the closing delimiter (`codeBreak`), as the editor's code ends with the line break it
    // holds and those columns. Four or more columns past it, where no fence opens and the line
    // goes on with the paragraph, the closing delimiter goes where the caret stands, after those
    // columns, and the code keeps its line break.
    const lineFrom = lineStart(text, place);
    const source = sourceLine(text, lineFrom);
    const lineIndent = lineView(source, found.quotes);
    const codeBlanks = inner?.code ? source.codeBlanks : undefined;
    const fences =
      /`{3}/.test(inner?.close ?? "") &&
      (lineIndent.quotes < found.quotes ||
        lineIndent.indent + (codeBlanks?.columnsAt(place) ?? 0) < contentIndent(head) + 4);
    const breakAt =
      lineFrom > start &&
      (!inner?.code || fences) &&
      place >= source.contentStart &&
      place <= (codeBlanks?.end ?? source.contentStart)
        ? lineEndAt(text, lineFrom - 1)
        : undefined;
    let codeBreak = "";
    if (breakAt !== undefined && inner?.code) {
      const span = codeSpanAt(text, nodes, inner.start);
      if (span === undefined) return undefined;
      const code = codePlace(text, span, place);
      cut = breakAt;
      codeBreak = ` ${(code.lines[code.line] ?? "").slice(0, code.at)}`;
    } else if (breakAt !== undefined) {
      const closing = closingPlace(
        text,
        nodes,
        inner?.wordsStart ?? boxEnd,
        breakAt,
        breakAt,
        inner?.flanking ?? false
      );
      // With no words of the mark before the caret but a hard break, the editor's caret stands
      // before the mark.
      if (inner !== undefined && closing.end === inner.wordsStart) {
        return newlineEdit(text, inner.start);
      }
      cut = closing.end;
      if (inner !== undefined) backslash = closing.backslash;
    } else if (inner !== undefined && !inner.code) {
      const before = text.slice(inner.wordsStart, place);
      cut = inner.wordsStart + before.trimEnd().length;
      if (cut === inner.wordsStart || resume === inner.wordsEnd) return undefined;
      if (loneBackslashEnds(text, nodes, inner.wordsStart, cut)) backslash = "\\";
    }
    const paddingEnd = /^[ \t]*/.exec(blanks)?.[0].length ?? 0;
    const padded =
      box === undefined && paddingEnd > 0
        ? newMarkerReading(text, head, lead, token, `${padding}${blanks.slice(0, paddingEnd)}`)
        : undefined;
    const keepsBlanks = padded !== undefined && padded.width > newWidth;
    if (keepsBlanks) writtenWidth = padded.width;
    const kept = box !== undefined || keepsBlanks ? blanks : blanks.slice(paddingEnd);
    const left = breakAt === undefined ? text.slice(cut, place) : "";
    const leftEnd = `${backslash}${codeBreak}${closers}${left}`;
    // A task's box alone on the marker line goes on to the new item with the words that open on
    // the next line, and the line left is a plain empty item (`movesBox`, `emptied`): the box and
    // the blanks after it go from that line, which ends with them at `cut`.
    const newBox = movesBox ? `${text.slice(words, words + 3)} ` : emptyBox;
    const line = `${leftEnd}${newMarker}${newBox}`;
    // The line the split leaves, which ends at `cut` and then `leftEnd`, can read as block syntax
    // once the words that went on past the caret are gone: a backslash goes before its words there,
    // after the marker on the marker line (`leftLineEscape`).
    const escapeAt = leftLineEscape(text, lineWordsAt(cut), cut, leftEnd);
    if (escapeAt !== undefined) edits.push({ end: escapeAt, start: escapeAt, text: "\\" });
    const lost = movesBox ? boxEnd - words : 0;
    if (movesBox) edits.push({ end: boxEnd, start: words, text: "" });
    // A non-code mark cannot open immediately before the remaining whitespace's line break: it
    // opens again at its next words, after each line's quotes and indent and whitespace
    // (`wordsAfterLine`). Where nothing but blanks stands between there and the end of the mark's
    // words, the mark would open again around none: the newline is the browser's own, as where
    // the words after the caret on its line are nothing but blanks.
    const reopenLater = inner !== undefined && !inner.code && resume === lineEnd;
    if (reopenLater) {
      reopen = wordsAfterLine(text, lineEnd, /^\s*/);
      if (reopen >= inner.wordsEnd) return undefined;
    }
    // A code span split here opens again first in the new item's words where no mark opens
    // around it; where its fence of three or more backticks would open fenced code there, as
    // where the span closes on a later line, it opens again with a shorter fence or goes on its
    // first line (`newItemCodeSpan`).
    let codeOpen = inner?.code ? inner.open : "";
    const outerOpeners = openers.slice(0, openers.length - codeOpen.length);
    if (inner?.code && outerOpeners === "" && box === undefined) {
      const opens = `${inner.open}${text.slice(resume, lineEnd)}`;
      const span =
        blockSyntaxEscape(opens, `${token}${padding}`) === undefined
          ? undefined
          : codeSpanAt(text, nodes, inner.start);
      if (span !== undefined) {
        const written = newItemCodeSpan(text, span, resume);
        codeOpen = `${written.fence}${inner.open.slice(span.run)}`;
        escapes.push(...written.edits);
      }
    }
    const reopened = reopenLater ? "" : `${outerOpeners}${codeOpen}`;
    edits.push({ end: resume, start: cut, text: `${line}${kept}${reopened}` });
    lineCaret = cut - lost + (escapeAt === undefined ? 0 : 1) + line.length;
    // With no blank first, the words typed there take the marks the new item's words open with,
    // but the editor's code mark does not reach words typed right before the code. Where the
    // marks open on a later line (`reopenLater`), the kept whitespace holds more than spaces and
    // tabs, so it is never empty.
    if (kept === "") lineCaret += outerOpeners.length + afterOpeners(text, nodes, resume) - resume;
    // With no mark open again and no task's new box before them, the words after the caret stand
    // at the start of the new item's content: the blanks before them, which outside marks hold
    // only spaces and tabs, widen the new marker's padding or go (`blockSyntaxEscape`). A code
    // span they open with whose fence would open fenced code is written so it does not, in place
    // of the backslash (`newItemCodeSpan`).
    if (inner === undefined && box === undefined) {
      const at = blockSyntaxEscape(text.slice(resume, lineEnd), `${token}${padding}${kept}`);
      if (at !== undefined) {
        const span = codeSpanAt(text, nodes, resume);
        if (span === undefined) escapes.push({ end: resume + at, start: resume + at, text: "\\" });
        else escapes.push(...newItemCodeSpan(text, span, resume).edits);
      }
    }
    // The run's next line goes on in the new item under its first line, the words after the
    // split; a row of a table GFM read before the key stays one.
    if (table !== undefined && runEnd > lineEnd) {
      const next = text.indexOf("\n", lineEnd) + 1;
      rows = rowsOutsideTables(text, table, next, runEnd);
    }
  }
  const shift = writtenWidth - oldWidth;
  const blankLine = atEnd && joinedEnd === undefined && placedLine === undefined;
  const after = placedLine ?? joinedEnd ?? lineEnd;
  shiftLaterLines(text, head, end, shift, found.quotes, edits, blankLine, after);
  if (bullet !== undefined) {
    // The later items of the list take the other bullet too, so they stay in it.
    const items = found.list.children;
    for (let index = items.indexOf(found.item) + 1; index < items.length; index++) {
      const later = marker(text, items[index], found.quotes);
      if (later === undefined) return undefined;
      edits.push({ end: later.at + later.token.length, start: later.at, text: bullet });
    }
  }
  // The escapes go in after any move of their lines, and after the new marker line where one goes
  // right before the words; a code span that goes on its first line takes in its later lines, and
  // so the moves of those lines go (`newItemCodeSpan`). Where a split mark opens again on a later
  // line, which happens only where no escape goes in, it opens again after any move of that line.
  // It is never a code span: the split inside words reopens later only outside code, and one at
  // the end of a line's words never falls inside a code span that goes on past the line, which
  // the list keys keep whole (`unitEdge`).
  const added = reopen === undefined ? escapes : [{ end: reopen, start: reopen, text: openers }];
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
  let joined = joinEdits(text, edits[0].start, edits[edits.length - 1].end, edits);
  // Judged in the text as the key writes it, where no edit takes it in, as one that puts a code
  // span on the new item's first line can (`newItemCodeSpan`), a line of the new item's words
  // under its first line reads as a table's row only as its delimiter row, under a header row of
  // as many cells right above it: `-|-` under `x | y`, the end of `a | x | y`, or under a lazy
  // line `x | y` the key moves to the new item's content column. A backslash goes before its first
  // character, as on the line the split leaves (`leftLineEscape`), so GFM reads the new item's
  // words as a paragraph. The escaped row can head a table in turn, over the line under it, so
  // the text is judged again after each.
  let pending = rows.filter((row) => !edits.some((edit) => edit.start <= row && row < edit.end));
  while (pending.length > 0) {
    const written = `${text.slice(0, joined.start)}${joined.replacement}${text.slice(joined.end)}`;
    const tables = fromMarkdown(written, TABLES).children;
    const row = pending.find((at) => {
      const line = lineStart(written, joined.map(at));
      const header = tableAt(written, tables, line);
      return header !== undefined && written.indexOf("\n", header) + 1 === line;
    });
    if (row === undefined) break;
    pending = pending.filter((at) => at !== row);
    edits.push({ end: row, start: row, text: "\\" });
    edits.sort((a, b) => a.start - b.start);
    joined = joinEdits(text, edits[0].start, edits[edits.length - 1].end, edits);
  }
  const planned = {
    caret: lineCaret,
    end: joined.end,
    start: joined.start,
    text: joined.replacement,
  };
  // The empty marker the split leaves on its line, or writes on a new item's line that holds no
  // words, at its place in the text the key writes.
  const empty = emptied
    ? { at: head.at, lineQuotes: found.lineQuotes, token: head.token.length }
    : newEmptyMarkerAt === undefined
      ? undefined
      : { at: newEmptyMarkerAt, lineQuotes: found.quotes, token: token.length };
  if (empty === undefined) return finish(planned);
  return finish(emptyMarkerEdit(text, edits, planned, caret, { ...empty, found, split: head.at }));
}

/** A word typed at the caret the newline key leaves (`listNewlineEdit`): letters alone, so it
 *  opens no syntax of its own. */
const TYPED_WORD = "Zed";

/** The newline key's edit, or a no-op edit if words typed at its caret would change a block
 *  (`keepsTypedBlocks`). Only a paragraph already in the caret's item, which those words begin,
 *  may join them. A later line becoming their heading's underline counts as a change too.
 *  Typing follows the two-marker rule (`listTypingEdit`), and is otherwise the browser's own.
 *  Undefined only where `newlineEdit` leaves the newline to the browser. */
export function listNewlineEdit(text: string, caret: number): NewlineEdit | undefined {
  const edit = newlineEdit(text, caret);
  if (edit === undefined || (edit.start === edit.end && edit.text === "")) return edit;
  const written = `${text.slice(0, edit.start)}${edit.text}${text.slice(edit.end)}`;
  const typing = listTypingEdit(written, edit.caret, TYPED_WORD) ?? {
    caret: edit.caret + TYPED_WORD.length,
    end: edit.caret,
    start: edit.caret,
    text: TYPED_WORD,
  };
  return keepsTypedBlocks(written, typing) ? edit : { caret, end: caret, start: caret, text: "" };
}
