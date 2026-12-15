import { fromMarkdown } from "mdast-util-from-markdown";

import {
  afterOpeners,
  literalDelimiterRun,
  splitMarks,
  stripsSpace,
  unitEdge,
} from "./textarea-list-inline";
import {
  itemDepth,
  itemLiftPlan,
  lineIsBlank,
  lineTarget,
  moveItem,
  shiftLines,
  writeLine,
} from "./textarea-list-move";
import {
  checkedNewline,
  type NewlineIntent,
  type NewlinePlan,
  TYPED_WORD,
} from "./textarea-list-newline-intent";
import { editedText, placeAfter } from "./textarea-list-readback";
import {
  type Block,
  blockEnd,
  blockLines,
  boxBlocks,
  caretLineItem,
  contentIndent,
  continuedLine,
  emptyItemChain,
  endsBreakRun,
  holdsWords,
  type Inline,
  type Item,
  interruptsParagraph,
  isEmptyItemChain,
  itemPlace,
  type List,
  type ListMarker,
  type Located,
  laterParagraph,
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
  type PrefixPiece,
  quotedBlankLine,
  type SourceEdit,
  sourceLead,
  sourceLine,
  TABLES,
} from "./textarea-list-source";

/**
 * Newline planning: the edit the newline key makes on a list item's line, its own or a later line
 * of its words, which splits the item, or moves out or ends an empty one, and where the caret then
 * stands (`listNewlineEdit`, `emptyItemPlan`), and the intent it names for the one contract that
 * judges each result (`textarea-list-newline-intent.ts`). The item moves it shares with Tab are in
 * `textarea-list-move.ts`, the reading of the source and the edit's shape (`NewlineEdit`) in
 * `textarea-list-source.ts` and the marks it splits in `textarea-list-inline.ts`. Making the edit
 * in the box is `textarea-list-keys.ts`'s.
 */

/** Padding is measured in the line the new marker writes, inside the whole box's containers.
 *  The probe word makes the parser expose whether blanks are padding or code indentation. It is
 *  the word the one contract types at the caret the key leaves (`TYPED_WORD`): where the key
 *  writes the new marker line as read here and leaves the caret at its end, as at the end of the
 *  text, the contract reads this same text, and the source reads it once. */
function newMarkerReading(
  text: string,
  head: ListMarker,
  lead: string,
  token: string,
  padding: string
): ListMarker {
  const line = `${lead}${token}${padding}${TYPED_WORD}`;
  const source = `${text.slice(0, head.end)}\n${line}${text.slice(head.end)}`;
  const read = markerAt(source, head.end + 1 + lead.length);
  if (read === undefined) throw new Error("The new marker has no parser content column");
  return read;
}

/** A new marker with no words cannot keep lazy paragraph lines without their missing containers.
 *  A lazy line keeps its own quotes, and the marker line's containers past them go in after those
 *  (`sourceLead`). A missing quote follows directly; before any other piece, a last quote with no
 *  blank needs its own space so the following indent keeps its columns past the quote's content.
 *  A fence or HTML block that `item` leaves open holds the text's last line of only blanks, which
 *  the item's content column takes in full, though micromark ends the block, and the item, at
 *  that line's start, past `end`: past a new content column its blanks would be the block's, so it
 *  moves too. */
function shiftLaterLines(
  text: string,
  head: ListMarker,
  end: number,
  item: Item,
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
  const open = item.position?.end.offset;
  if (shift === 0 || open === undefined || open <= end || text.includes("\n", open)) return;
  const line = sourceLine(text, open);
  if (lineIsBlank(text, line, depth) && lineView(line, quotes).indent >= content) {
    writeLine(line, shift, lineTarget(line, depth), edits);
  }
}

/** Where the newline key's new marker line goes in the item whose marker `head` reads, which ends
 *  at `end` inside `quotes` quotes, for a split on the line that ends at `lineEnd`, the marker
 *  line or the later line a mark that the split follows ends on (`place`): right there, or,
 *  where blank lines follow that line and the item goes on after them, at the end of the last
 *  blank line, so those lines, which the key does not write, keep their bytes. A marker that ends
 *  its line before a blank line starts an empty item, which would hold none of what follows.
 *  Where what follows them is a sublist whose first item cannot interrupt a paragraph
 *  (`interruptsParagraph`), such as an empty item, the words typed on a marker line of its own
 *  right before that sublist would read its first item as more of their paragraph: there
 *  `sublist` reads that first item's marker, which the new marker line takes on its line, but
 *  for a task's new item, whose box would make that marker words (`listNewlineEdit`). */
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
        ? { place, sublist: next }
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
 *  read the marks' delimiters as words: it is a backslash of the words, which a second backslash
 *  keeps, as the editor writes it. A hard break, a backslash right before the end of a line the
 *  paragraph goes on past, ends no words here: the split item keeps it (`completedBreakRun`). A
 *  backslash that ends a bare web address belongs to the address, which a delimiter right after
 *  it ends, so it ends no words here and stays as it is. */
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

/** A split can make literal delimiters flank words, or expose a shortcut reference or an
 *  autolink. The original text leaf distinguishes those characters from existing marks; a link's
 *  own words are its mark's, and an autolink is already a unit, so neither is literal here. */
function literalTextAt(
  nodes: readonly Inline[],
  at: number
): Extract<Inline, { readonly type: "text" }> | undefined {
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined || at < start || at >= end) continue;
    if (node.type === "text") return node;
    if (node.type === "link" || node.type === "linkReference") return undefined;
    if ("children" in node) {
      const found = literalTextAt(node.children, at);
      if (found !== undefined) return found;
    }
  }
  return undefined;
}

/** Whether a delimiter run between `before` and `after` can open (`left`) or close (`right`), by
 *  CommonMark's flanking rules; a line's start or end is whitespace. */
function flanking(before: string, after: string) {
  const space = (char: string) => char === "" || /\s/u.test(char);
  const mark = (char: string) => /[\p{P}\p{S}]/u.test(char);
  return {
    left: !space(after) && (!mark(after) || space(before) || mark(before)),
    right: !space(before) && (!mark(before) || space(after) || mark(after)),
  };
}

/** A literal delimiter run that the split cuts where one of its parts can open or close a mark at
 *  its new edge, or one that the split leaves at the end of the first item's words or at the
 *  start of the new item's words where that new edge lets it open or close a mark it could not
 *  before. A run neither part of which can open or close stays the same words without escapes. A
 *  run whose flanking the edge does not widen stays as it is, for the block-syntax escapes of each
 *  side to judge. */
function literalSplitRun(
  text: string,
  nodes: readonly Inline[],
  at: number
): readonly [number, number] | undefined {
  const inside = literalDelimiterRun(text, nodes, at);
  if (inside !== undefined) {
    const first = flanking(text[inside[0] - 1] ?? "", "");
    const second = flanking("", text[inside[1]] ?? "");
    return first.left || first.right || second.left || second.right ? inside : undefined;
  }
  const charAt = /[*_~]/.test(text[at] ?? "") ? at : at - 1;
  const node = literalTextAt(nodes, charAt);
  const char = text[charAt];
  const from = node?.position?.start.offset;
  const to = node?.position?.end.offset;
  if (from === undefined || to === undefined || !/[*_~]/.test(char ?? "")) return undefined;
  let start = charAt;
  let end = charAt + 1;
  while (start > from && text[start - 1] === char) start--;
  while (end < to && text[end] === char) end++;
  let escapes = 0;
  while (start - escapes > from && text[start - escapes - 1] === "\\") escapes++;
  if (escapes % 2 === 1) start++;
  if (start >= end || (start !== at && end !== at)) return undefined;
  const before = text[start - 1] ?? "";
  const after = text[end] ?? "";
  const was = flanking(before, after);
  const now = start === at ? flanking("", after) : flanking(before, "");
  return (now.left && !was.left) || (now.right && !was.right) ? [start, end] : undefined;
}

/** A parsed inline child can end at the next line's start, before that line's containers.
 *  Those containers are not part of closing syntax relocated onto the split's earlier line. */
function relocatedClose(text: string, wordsEnd: number, end: number): string {
  return text.slice(Math.max(wordsEnd, sourceLine(text, wordsEnd).contentStart), end);
}

/** Where the words from `wordsStart` to `to` among the inline `nodes` end where the newline key
 *  ends an item's words or closes the marks it splits after them. Where `flanking`, as for
 *  strong, emphasis and strikethrough, which close after no Unicode whitespace, they end before
 *  what of it ends them; else before the spaces and tabs CommonMark drops at a line's end, as a
 *  link keeps the rest (`cut`). A backslash that ends the words left before closing delimiters,
 *  also one at the end of the paragraph's last line, which GFM reads as a word, is a backslash of
 *  the words, which keeps a second one before them (`backslash`, `loneBackslashEnds`). */
function closingPlace(
  text: string,
  nodes: readonly Inline[],
  wordsStart: number,
  to: number,
  flanking: boolean
) {
  const words = text.slice(wordsStart, to);
  const cut = wordsStart + (flanking ? words.trimEnd() : words.replace(/[ \t]+$/, "")).length;
  return { backslash: loneBackslashEnds(text, nodes, wordsStart, cut) ? "\\" : "", cut };
}

/** The run of hard breaks right before `at` among the inline `nodes`, where `at` stands at the
 *  start of the words of the line after the run, or at the end of the line its last break ends,
 *  which stands after that break, its later edge where both are as near: where it
 *  starts, each break as written up to its line break (`spellings`, a backslash or spaces), and
 *  where the words after it start (`place`). The split item keeps the run, one break or more, and
 *  breaks need content after them to stay breaks rather than a backslash of the words or nothing.
 *  A caret before a break's source is not after that break, even when the line's container prefix
 *  maps it there. Undefined where no break stands right before `at`, and where a mark's closing
 *  delimiter stands between them, as where a link closes right after the run. */
function completedBreakRun(text: string, nodes: readonly Inline[], at: number) {
  const spellings: string[] = [];
  let start = 0;
  let end = 0;
  const visit = (nodes: readonly Inline[]): void => {
    for (const node of nodes) {
      const from = node.position?.start.offset;
      const to = node.position?.end.offset;
      if (from === undefined || to === undefined || from >= at) continue;
      if ("children" in node) {
        visit(node.children);
      } else if (
        node.type === "break" &&
        (to <= at || (at === lineEndAt(text, from) && to === text.indexOf("\n", at) + 1))
      ) {
        if (spellings.length === 0) start = from;
        spellings.push(text.slice(from, lineEndAt(text, from)));
        end = to;
      } else {
        spellings.length = 0;
      }
    }
  };
  visit(nodes);
  if (spellings.length === 0) return undefined;
  const place = sourceLine(text, end).contentStart;
  return at > place ? undefined : { place, spellings, start };
}

/** The newline key at the end of a link's words on a line of an item's words, the marker line or
 *  a later one, where two or more spaces end the line, a hard break, with the caret before them
 *  or among them, and the link goes on past it with nothing but blanks: from `from`, where its
 *  words end, to `closer`, where its closing delimiter starts. Only a link or a full reference
 *  link holds such words, which a flanking mark cannot end with. The editor's caret stands before
 *  the break there, and its Enter leaves the new item the hard break alone, which GFM reads as no
 *  words, so the link's words end at `from`, with `backslash` and its closing delimiter right
 *  after them, and the key splits after the link, on the line it now closes on
 *  (`listNewlineEdit`): the new item starts after the link and takes what follows it there. A
 *  browser's newline at the caret would leave a blank line inside the link, and with it the
 *  link's delimiters as words. Undefined where the split after the link is the browser's own. */
function endWordsAt(
  text: string,
  from: number,
  backslash: string,
  closer: number
): NewlinePlan | "unchanged" | undefined {
  const joined = text.slice(0, from) + backslash + text.slice(closer);
  const cut = from + backslash.length;
  const plan = newlinePlan(joined, cut);
  if (plan === undefined || plan === "unchanged") return plan;
  // Compose the preparatory join with the split without discarding the source spans of later
  // blocks, whose marker columns the split can change independently.
  const overlapping = plan.edits.filter((edit) => edit.start < cut && edit.end > from);
  const start = Math.min(from, ...overlapping.map((edit) => edit.start));
  const end = Math.max(cut, ...overlapping.map((edit) => edit.end));
  const part = editedText(
    joined.slice(start, end),
    overlapping.map((edit) => ({
      end: edit.end - start,
      start: edit.start - start,
      text: edit.text,
    }))
  );
  const edits: SourceEdit[] = [
    ...plan.edits.filter((edit) => edit.end <= from),
    { end: end - cut + closer, start, text: part },
    ...plan.edits
      .filter((edit) => edit.start >= cut && edit.end > from)
      .map((edit) => ({
        end: edit.end - cut + closer,
        start: edit.start - cut + closer,
        text: edit.text,
      })),
  ];
  return { ...plan, edits };
}

/** The list `item` holds whose first item's marker stands at `at` in `text`, as the sublist after
 *  any of the item's own paragraphs that `newItemPlace` finds; undefined anywhere else, as where
 *  that marker stands in code. */
function sublistAt(item: Item, at: number): List | undefined {
  return item.children.find(
    (block): block is List => block.type === "list" && block.position?.start.offset === at
  );
}

/** An unclosed fence in the previous item's final block ends at this marker's line because the
 *  marker closes its container. Blank separators would instead become code content, so close the
 *  fence at its holder's content column before writing those separators. */
function removedFenceClosure(text: string, start: number, found: Located): string | undefined {
  let holder = found.previous;
  if (holder === undefined) return undefined;
  let block: Block | undefined = holder.children.at(-1);
  let quotes = found.quotes;
  while (block !== undefined) {
    if (block.type === "list") {
      const item = block.children.at(-1);
      if (item === undefined) return undefined;
      holder = item;
      block = item.children.at(-1);
    } else if (block.type === "blockquote") {
      quotes++;
      block = block.children.at(-1);
    } else {
      break;
    }
  }
  const at = block?.position?.start.offset;
  const end = block?.position?.end.offset;
  if (
    block?.type !== "code" ||
    at === undefined ||
    end === undefined ||
    lineStart(text, end) !== start ||
    quotes !== found.quotes
  ) {
    return undefined;
  }
  const fence = /^(`{3,}|~{3,})/.exec(text.slice(at, lineEndAt(text, at)))?.[0];
  const itemAt = holder.position?.start.offset;
  const head = itemAt === undefined ? undefined : markerAt(text, itemAt, quotes);
  if (fence === undefined || head === undefined) return undefined;
  const line = sourceLine(text, at);
  const lead = sourceLead(line, at);
  const indent = line.contentColumn - head.contentColumn;
  return `${lead.slice(0, lead.length - indent)}${fence}`;
}

/** The plain form of the newline key on an empty item that holds nothing beyond its marker line,
 *  which starts at `start` and whose marker `head` reads, nothing after the marker but maybe an
 *  empty task's box, `[ ]` or `[x]`, as the Proof editor's Enter there. The last item of a
 *  sublist moves out one level, as Shift+Tab moves it (`itemLiftPlan`), and the caret ends at the
 *  end of its marker line; where Shift+Tab changes nothing, as where it would move the item by no
 *  column, the key changes nothing too, and where no lift can be planned, its marker goes as
 *  below. A bare marker gets the space after it that typing into the item needs. An empty task
 *  stays a task, as the editor lifts one: its moved line keeps the blanks after its box, which
 *  becomes unchecked, or gets one space where none follow it, so the words typed there are the
 *  task's. Where the parent item holds blocks
 *  after the sublist, the key changes nothing (row X2): the editor's Enter there puts them in a new
 *  item after the moved one, whose marker would go on a line of those blocks. Any other empty item
 *  loses its marker, a task's box with it, and its line becomes a paragraph line: in a sublist, of
 *  the parent item, at that item's content column; at the first level, outside the list. A blank
 *  line, inside the item's quotes, then goes between that line and each line with words right
 *  before and after it, so the words typed there are a paragraph of their own and the list items
 *  around it stay items. An open fence that the removed marker ended closes before the new blank
 *  lines (`removedFenceClosure`), so they cannot grow its code value. The caret ends on the empty
 *  line, after its indent. Where anything but quotes
 *  and blanks stands before the item's marker on its line, the marker of another item, its
 *  parent's, as in `- - `, or that of an item a quote on the line stands in, as in `- > - `, that
 *  line is the other item's marker line, and the key removes the empty item's marker. Where the
 *  enclosing markers left would read as a thematic break, the innermost of them go on lines of
 *  their own until none does (`ownLineMarkers`). The caret ends where the removed marker was,
 *  and the words typed there are the other item's, or its quote's. The plan moves no later line:
 *  the one contract (`checkedNewline`) changes nothing
 *  where the text it writes would take a later block out of its place (row X1), as where a later
 *  item or block that the empty item kept apart would go on with the item before it. */
function emptyItemPlan(
  text: string,
  start: number,
  found: Located,
  head: ListMarker
): NewlinePlan | "unchanged" {
  if (found.parent !== undefined && found.list.children.at(-1) === found.item) {
    if (found.after.length > 0) return "unchanged";
    const lift = itemLiftPlan(text, found);
    if (lift === "unchanged") return "unchanged";
    if (lift !== undefined) {
      const { edits, moved } = lift;
      const words = head.at + head.token.length + head.padding.length;
      const rest = text.slice(words, head.end);
      const unchecked = rest === "" ? "" : `[ ]${rest.slice(3) || " "}`;
      if (rest !== unchecked) edits.push({ end: head.end, start: words, text: unchecked });
      edits.sort((a, b) => a.start - b.start);
      const intent: NewlineIntent = { item: head.at, kind: "lift", moved };
      return { caret: placeAfter(edits)(head.end), edits, intent };
    }
  }
  const intent: NewlineIntent = { item: head.at, kind: "remove" };
  if (head.split !== undefined) {
    const line = sourceLine(text, start);
    const previous = line.pieces
      .filter((piece) => piece.kind === "list" && piece.start < head.at)
      .at(-1);
    const outer = previous === undefined ? undefined : markerAt(text, previous.start);
    const edits: SourceEdit[] = [];
    let shift = 0;
    if (outer !== undefined && endsBreakRun(text, outer.at)) {
      // Removing the inner marker must not turn the enclosing empty items into a thematic break.
      for (const piece of ownLineMarkers(text, start, outer)) {
        const own = `\n${sourceLead(line, piece.start)}`;
        edits.push({ end: piece.start, start: piece.start, text: own });
        shift += own.length;
      }
    }
    edits.push({ end: head.end, start: head.at, text: "" });
    return { caret: head.at + shift, edits, intent };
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
  const above = start > 0 && holdsWords(text, lineStart(text, start - 1), found.quotes);
  const next = text.indexOf("\n", head.end) + 1;
  const closing = found.parent === undefined ? removedFenceClosure(text, start, found) : undefined;
  const before = closing === undefined ? (above ? blank : "") : `${closing}\n${blank}`;
  const edits: SourceEdit[] = before === "" ? [] : [{ end: start, start, text: before }];
  edits.push({ end: head.end, start: from, text: indent });
  if (next > 0 && holdsWords(text, next, found.quotes)) {
    edits.push({ end: next, start: next, text: blank });
  }
  return { caret: from + before.length + indent.length, edits, intent };
}

/** The edits of the marker line of a split item, a line that starts at `start` and that a split at
 *  the start of the item's words leaves with nothing after its markers, and how far they move each
 *  later place on that line (`shift`), where `bullet` is the bullet the item's list takes in place
 *  of its own, if any. */
interface EmptiedLine {
  readonly bullet: string | undefined;
  readonly edits: readonly SourceEdit[];
  readonly shift: number;
}

/** The marker line of a split that leaves words on it, or whose markers read as items. */
const NO_LINE_EDITS: EmptiedLine = { bullet: undefined, edits: [], shift: 0 };

/** The edits that keep the emptied marker line of the item whose marker `head` reads, which starts
 *  at `start`, from reading as a thematic break (`EmptiedLine`). Where its markers end with three
 *  or more of one bullet (`endsBreakRun`), the list takes the other bullet, `*` for `-` and `-`
 *  for `*`: on that line one byte takes the place of one, so no later place on it moves, and the
 *  new marker and each later item of the list take that bullet too (`newlinePlan`). Where the
 *  other bullet would join the list to the list next to it (`joinsAdjacentList`), every bullet
 *  stays, and the emptied marker goes on a line of its own at the list's column, after `lead`, as
 *  each marker before it does while the markers left would still read as a thematic break
 *  (`ownLineMarkers`): each later place on the line moves past the line breaks and the leads put
 *  in before those markers. No edit where the line reads as items. */
function emptiedLine(
  text: string,
  start: number,
  found: Located,
  head: ListMarker,
  lead: string
): EmptiedLine {
  if (!endsBreakRun(text, head.at)) return NO_LINE_EDITS;
  const bullet = head.token === "-" ? "*" : "-";
  if (!joinsAdjacentList(text, found, bullet)) {
    const edits = [{ end: head.at + head.token.length, start: head.at, text: bullet }];
    return { bullet, edits, shift: 0 };
  }
  const line = sourceLine(text, start);
  const edits: SourceEdit[] = [];
  let shift = 0;
  for (const piece of ownLineMarkers(text, start, head)) {
    const own = `\n${piece.start === head.at ? lead : sourceLead(line, piece.start)}`;
    edits.push({ end: piece.start, start: piece.start, text: own });
    shift += own.length;
  }
  return { bullet: undefined, edits, shift };
}

/** The markers of the line that starts at `start` that go on lines of their own, each at its
 *  column, where the list of the item whose marker `head` reads cannot take the other bullet
 *  (`emptiedLine`): that marker, and each marker before it while the markers left on the line,
 *  with nothing after them, would still read as a thematic break (`endsBreakRun`). */
function ownLineMarkers(text: string, start: number, head: ListMarker): readonly PrefixPiece[] {
  const { pieces } = sourceLine(text, start);
  const markers = pieces.filter((piece) => piece.kind === "list" && piece.start <= head.at);
  let kept = markers.length - 1;
  while (kept > 0 && endsBreakRun(text, markers[kept - 1].start)) kept--;
  return markers.slice(kept);
}

/** Whether the list `found` stands in would join the list right before or right after it, among
 *  the blocks of the item or quote that holds them, were its items to take `bullet`: a bullet list
 *  of that bullet there goes on as one list with it. */
function joinsAdjacentList(text: string, found: Located, bullet: string): boolean {
  return [found.before, found.after[0]].some((node) => {
    if (node?.type !== "list" || node.ordered === true) return false;
    const first = node.children[0];
    return first !== undefined && marker(text, first, found.quotes)?.token === bullet;
  });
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
 *  It goes before the first character of a reference definition, a thematic break, a code fence
 *  or an HTML block, which CommonMark reads in the whole line, `marker` included, the new item's
 *  marker and padding that go before the words on their line: `- --` is a break, though `--`
 *  alone is words (`lineStartOf`, `lineReadsAsText`). The writer's line ends with no spaces or
 *  tabs, which CommonMark drops there. Undefined where GFM reads the words as they stand. */
function blockSyntaxEscape(words: string, marker = ""): number | undefined {
  const line = words.replace(/[ \t]+$/, "");
  if (/^(?:[-+*]|#{1,6})(?:[ \t]|$)|^>/.test(line)) return 0;
  const number = /^\d+(?=[.)](?:[ \t]|$))/.exec(line);
  if (number !== null) return number[0].length;
  // A task's box (`taskCheckboxText`), a directive's `:::` with more after it, `::name`, and
  // `:name` on a line that holds a `{` (`unsupportedDirectiveReason`).
  if (/^\[[ xX]\](?:[ \t]|$)|^:::.|^::[\w-]/.test(line)) return 0;
  if (/^:[\w-]/.test(line) && line.includes("{")) return 0;
  if (!/^[-*_`~<[]/.test(line)) return undefined;
  return escapeChangesBlocks(`${marker}${words}`, marker.length) ? 0 : undefined;
}

/** Whether a backslash at `at` changes the blocks GFM reads in `markdown`, its tables included
 *  (`blockKinds`). */
function escapeChangesBlocks(markdown: string, at: number): boolean {
  const escaped = `${markdown.slice(0, at)}\\${markdown.slice(at)}`;
  return blockKinds(markdown).join(" ") !== blockKinds(escaped).join(" ");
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
 *  items (difference (2) of R7). The backslash keeps them words, before a bullet or a number's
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
  const escapeAt = blockSyntaxEscape(line, lead);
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
 *  blocks GFM reads in the text up to the line's end as the key writes it, judged with the lines
 *  before the line and with GFM's tables (`escapeChangesBlocks`), the backslash goes there, as the
 *  editor's writer escapes a line that would read otherwise (`lineReadsAsText` in
 *  `packages/envoy/internal/dispatch/pmdoc/escape.go`). It goes there too where what stays is list
 *  markers alone, as `2. ` once the words after it go: right under the paragraph's words the box
 *  reads them as empty items (`emptyItemChain`, difference (2) of R7), though GFM reads them as
 *  words, and the writer escapes a bullet or a number's `.` or `)` that opens a line's words. Not
 *  on a lazy line (`lazy`), short of the item's quotes or content column: a blank line before it
 *  would leave the item, so the box reads no empty item of the item there, and markers alone stay
 *  more of its words in both readings. Undefined where the line reads as words, as where its
 *  words before `cut` open with none of the characters that open a block. */
function leftLineEscape(
  text: string,
  words: number,
  cut: number,
  closing: string,
  lazy: boolean
): number | undefined {
  const line = text.slice(words, cut);
  if (!/^[-+*#=_>`~<|:[\d]/.test(line)) return undefined;
  const at = words + (/^\d+(?=[.)])/.exec(line)?.[0].length ?? 0);
  if (!lazy && emptyItemChain(`${line}${closing}`)) return at;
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

/** The edit that writes the code of the code span `span` from `from` on, the span's start or a
 *  place in its code, as GFM reads it (`codePlace`), on the line where that place stands, with the
 *  closing delimiter, the span's own fence: each line ending in it becomes the one space GFM reads
 *  it as, and each column of a later line past its containers' stays, so GFM reads the same code,
 *  which is the editor's, whatever content column the line's item then takes. A space goes at each
 *  end of the code where CommonMark strips one from each end of the span's own. */
function codeOnOneLine(text: string, span: CodeSpan, from: number): SourceEdit {
  const { end, run, start } = span;
  const fence = text.slice(start, start + run);
  const { at, line, lines, pad } = codePlace(text, span, from);
  const code = [(lines[line] ?? "").slice(at), ...lines.slice(line + 1)].join(" ");
  const lead = from === start ? pad : "";
  return { end, start: Math.max(from, start + run), text: `${lead}${code}${pad}${fence}` };
}

/** The code spans among the words `nodes`, or inside their marks, that open at or after `from` in
 *  `text` and go on past the line they open on. */
function codeSpansPastLine(text: string, nodes: readonly Inline[], from: number): CodeSpan[] {
  const spans: CodeSpan[] = [];
  for (const node of nodes) {
    const at = node.position?.start.offset;
    if (node.type === "inlineCode") {
      const span = at === undefined || at < from ? undefined : codeSpanAt(text, [node], at);
      if (span !== undefined && text.slice(span.start, span.end).includes("\n")) spans.push(span);
    } else if ("children" in node) {
      spans.push(...codeSpansPastLine(text, node.children, from));
    }
  }
  return spans;
}

/** How the newline key writes the code span `span`, whose fence of three or more backticks would
 *  open fenced code at the start of the new item's words, as where the span closes on a later
 *  line, from `from` on: the span's start, where it opens those words, or a place in its code, on
 *  any of its lines, where the key splits it and it opens again there with `fence`. Where a
 *  shorter fence fits (`shortCodeFence`), both delimiters take it, the opening one in the source
 *  only where the span starts at `from`. Where none does, the span keeps its fence, and its code
 *  from `from` on goes on the new item's first line with the closing delimiter
 *  (`codeOnOneLine`): that line holds the closing fence, and a fence whose line holds another
 *  backtick opens no fenced code. `edits` are the edits of the source from `from` on, in order. */
function newItemCodeSpan(
  text: string,
  span: CodeSpan,
  from: number
): { readonly fence: string; readonly edits: readonly SourceEdit[] } {
  const { end, run, start } = span;
  const closer = end - run;
  const short = shortCodeFence(text.slice(Math.max(from, start + run), closer));
  if (short !== undefined) {
    const closing = { end, start: closer, text: short };
    const edits = from === start ? [{ end: start + run, start, text: short }, closing] : [closing];
    return { edits, fence: short };
  }
  return { edits: [codeOnOneLine(text, span, from)], fence: text.slice(start, start + run) };
}

/** The edits that keep the words opening at `at` from reading as block syntax, where
 *  `blockSyntaxEscape` found it `syntaxAt` characters in: a code span there is rewritten
 *  (`newItemCodeSpan`), and other syntax gets a backslash. An HTML tag right at `at` gets an empty
 *  inline link before it instead, since a backslash would turn its real atom into text; the link
 *  adds no text leaf or atom. */
function openingSyntaxEdits(
  text: string,
  nodes: readonly Inline[],
  at: number,
  syntaxAt: number | undefined
): readonly SourceEdit[] {
  if (syntaxAt === undefined) return [];
  const span = codeSpanAt(text, nodes, at);
  if (span !== undefined) return newItemCodeSpan(text, span, at).edits;
  const html =
    syntaxAt === 0 &&
    nodes.some((node) => node.type === "html" && node.position?.start.offset === at);
  return [{ end: at + syntaxAt, start: at + syntaxAt, text: html ? "[]()" : "\\" }];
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
  const escapeEdits = openingSyntaxEdits(text, nodes, wordsAt, inWords);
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
 *  included, on the first line of its first paragraph where its marker line holds nothing after
 *  the marker (`continuedLine`), and on the first line of a later paragraph that it holds right
 *  among its own blocks (`laterParagraph`), the caret stands in that paragraph's words, as the
 *  Proof editor's does: the editor holds the line break, with the quotes and indent after it, as
 *  one space of the words, so a caret in those quotes and indent stands at the start of the line's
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
  const held = continuedLine(text, caretLine, tree, true) ?? laterParagraph(text, caretLine, tree);
  if (held !== undefined) {
    const own = ownLineItem(text, held.item, tree);
    const { words } = held;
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
 *  cells stood above it before the key. In that header, a leading framing pipe stays syntax:
 *  escaping it would put a literal pipe in the first cell, so the escape goes before the first
 *  cell's words instead. None where `from` is 0, which no line under another starts at. */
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
 *  line as empty items even where Dispatch still reads paragraph words. A code span's bytes are
 *  never such literal text. */
function paragraphOpeningWords(
  text: string,
  nodes: readonly Block[],
  from: number
): { readonly at: number; readonly markers: boolean }[] {
  const lines: { readonly at: number; readonly markers: boolean }[] = [];
  const visit = (blocks: readonly Block[]) => {
    for (const block of blocks) {
      if (block.type === "list" || block.type === "listItem" || block.type === "blockquote") {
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
        if (/^[-+*#=_>`~<|:[\d]/.test(slice) && !/^\[[ xX]\](?:[ \t]|$)/.test(slice)) {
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
            at: words + (/^\d+(?=[.)])/.exec(slice)?.[0].length ?? 0),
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
 *  keeps its blanks, strong, emphasis and strikethrough close before GFM's Unicode whitespace
 *  before the caret and open again after it after the caret, and a link, whose brackets close and
 *  open beside any blank, keeps every blank at the split inside them, at both edges, ordinary
 *  spaces and tabs included, with the marks inside it closing before those blanks and opening
 *  after them; a line break the split takes the place of, with the spaces and tabs CommonMark
 *  drops around it, is the split point, not blanks it keeps.
 *  Whitespace outside the marks starts the new item's words, after a task's new box, and the
 *  caret ends before it; inside a link it ends after the link's opening bracket. After a plain
 *  marker, leading spaces and tabs outside a link stay where
 *  the parser reads them as wider padding; where they would instead open code, they go. Later
 *  blocks move by the resulting parsed content column. Where no whitespace comes first, the caret
 *  ends past the opening delimiters of the new item's marks (`afterOpeners`), so the words typed
 *  there take those marks, as in the editor, but
 *  before a code span's, which the editor does not extend to words typed before it. On a later
 *  line, a caret at the start of its words stands after the line break the editor holds as a
 *  space, and the split takes the place of that line break and the whitespace before it, where
 *  the words before it end, as at the end of their line (`closingPlace`). A run of one or more
 *  hard breaks there instead stays, each as written, and a caret at the end of the line that a
 *  hard break ends stands after it, the later edge where both are as near, so it splits there too
 *  (`completedBreakRun`). A link that holds the run closes after it, on the next
 *  line at the item's content column, with the marks around it, and opens again in the new item;
 *  the marks inside it close before the run, and so do all of them where no link holds it, and an
 *  empty inline link, which contributes no native content but keeps those breaks inside the old
 *  paragraph, goes after the run. Where a link closes right after the run, the split is after it.
 *  Where those words open the item's first paragraph
 *  after a marker line that holds none of them, every caret on that marker line stands there too
 *  (`newlineItem`): the item keeps its marker line, empty, and the new item takes the words on its
 *  own marker line, as the editor's Enter at the start of those words leaves them; a task's box
 *  alone on the marker line stays there, with the item's lines, and the new item goes above them
 *  as above any kept box, below. A code span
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
 *  character of each such row, past a framing pipe where the row is a kept table's header
 *  (`rowsOutsideTables`), judged in the text as the key writes it, so GFM reads the new item's
 *  words as a paragraph and the table with the same cells. At the start of the marker line's
 *  words, the split item's own line keeps its bytes, a task's box among them, but for a number
 *  that counts on and the padding that keeps its content column where that number gains a digit,
 *  and a new empty item goes above it: its indent as spaces, its marker and one space, and after a
 *  task's marker an unchecked box and one space, as the editor's Enter writes one.
 *  Where markers share the line, the new empty item keeps that line, the markers before
 *  the split item's with it, and the split item's marker goes on a line of its own, after those
 *  markers' columns as spaces. Where the line the new empty item holds has nothing after its
 *  marker, as where markers share the line, and
 *  Dispatch's readers would read that empty marker as words, as right after a paragraph or a
 *  definition, which an item with nothing after its marker cannot interrupt, the one contract
 *  writes a form with a blank line before it, or before the topmost line of the difference-(2)
 *  run that holds it (`checkedNewline`); where it ends with three or more markers of one
 *  bullet, which CommonMark reads as a thematic break, the list takes the other bullet on that
 *  line, on the new marker and on each later item, so GFM reads the editor's items, but where
 *  the other bullet would join the list to the list next to it, every bullet stays and the
 *  emptied marker goes on a line of its own at the list's column, as each marker before it does
 *  while the markers left would still read as a thematic break (`emptiedLine`). The caret ends
 *  at the start of the words the new item
 *  takes, past their marks' opening delimiters. At the end of the words the new item's marker line
 *  holds none,
 *  Dispatch's readers must read its marker as the new item, where the box reads it, as the
 *  contract checks, and the caret ends at its end. A mark that goes on past the line closes at the
 *  end of its words there and opens again where the new item's words start, on the next line. A
 *  link
 *  closes and opens beside any whitespace, so there it keeps the Unicode whitespace that ends its
 *  words on the line, as the editor's link does, and opens again at its next character that is no
 *  space or tab. Where only spaces and tabs, which CommonMark drops at a line's end, stand before
 *  the caret in the link's words, the editor's caret stands before the link, and the key splits
 *  there; where only spaces, tabs and the line break stand after it, which the editor holds as one
 *  space of the link's words, the new item holds the link over one space, and the caret ends
 *  before it. Where two or more spaces there that the caret stands before or among are a hard
 *  break, the editor's new item holds the break alone, which GFM reads as no words: the link's
 *  words end at the caret and the new item starts after the link (`endWordsAt`). A caret in the
 *  closing delimiter of a mark that goes on past the line,
 *  as a link whose title or destination does, stands after the mark (`splitMarks`), on the line
 *  it ends on: the split is on that line, so the mark stays whole in the item. On a blank marker
 *  line, nothing after the marker but maybe a task's box, `[ ]` or `[x]`, of an item that holds
 *  more but no words on the next line, the new item goes above the kept content. A task leaves
 *  an unchecked empty task above its kept box, with a space after each box where none followed
 *  it, and so it does above a box alone on its marker line before the item's words on the next
 *  line (`keptBox`). The caret stays after the kept box, at the start of those words where they
 *  follow: Markdown cannot write the editor's task with an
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
 *  words goes after them, right before that content, and they keep their bytes, as no line the
 *  key writes. A task's new box keeps an empty first paragraph, with a blank line between the box
 *  and that content. Where that content is a sublist whose first item cannot interrupt a
 *  paragraph (`newItemPlace`), an empty item or one numbered other than 1, the new marker line
 *  instead takes that item's marker on its line, right after the new marker and its one space,
 *  at the new item's content
 *  column, as in `- - `, which is how the editor writes an item that opens with a sublist, and the
 *  caret ends before that marker, where words typed go on the new item's line and that marker moves
 *  under them (`listTypingEdit`). Each item of the sublist moves to that column with its lines, as
 *  Shift+Tab moves the items it adopts, so the sublist keeps its items and theirs, wherever each
 *  was written, and the blocks after it stay where they are but for a wider number's move, at the
 *  new item's content column, so they stay in the new item.
 *  After a task, whose new item gets an empty box, that box would make the marker after it words,
 *  so there the new marker line, with its box and a blank line after it, goes before the sublist
 *  as before any other content: the box gives the new item content, so the item goes on past
 *  that blank line and holds the sublist, and the words typed after the box are the task's, as in
 *  the editor. So does the new marker line, without the box and its blank line, of any item where
 *  CommonMark reads no list there.
 *  Where marks close before the caret, an unescaped backslash that ends their words gets a second
 *  one, so it escapes no closing delimiter, also at the end of the paragraph's last line, where a
 *  backslash is no hard break but a word (`loneBackslashEnds`, `closingPlace`).
 *  Where a split cuts a run of literal emphasis or strikethrough delimiters, both halves are
 *  escaped where either can open or close a mark at its new edge: changing the run's length can
 *  make delimiters pair that GFM read as literal words before the split (`literalDelimiterRun`).
 *  Where neither can, as in a run of tildes between spaces, they stay the same words without
 *  escapes. A whole literal run that the split leaves at an edge
 *  of the words is escaped only where that edge lets it open or close a mark it could not before;
 *  literal `][` and an exposed protocol or `www.` get a backslash for the same reason
 *  (`literalSplitRun`, `literalTextAt`).
 *  Where the words the new item's content opens with, after the caret on its line or on the line
 *  after it that goes on with the paragraph the key splits at the line's end, would open a
 *  block there, a list, a heading, a quote, a reference definition, a thematic break, code, HTML,
 *  a directive or a task's box, where they were words, a backslash escapes their first character,
 *  or a number's `.` or `)`, as the editor's writer escapes the start of a paragraph's line,
 *  and the caret ends
 *  before it (`blockSyntaxEscape`); where that later line stands four or more columns past
 *  the new item's content column, which reads as code, it goes at that column, its indent, which
 *  is no word, dropped (`continuationEscape`). Where the words after the caret, or on that later
 *  line, open with a code span, one that starts there or the split one, which opens again there,
 *  whose fence of three or more backticks would open fenced code, as where the span closes on a
 *  later line, no backslash goes in: both of the span's delimiters take a fence of one or two
 *  backticks instead, one that no run of backticks in its code matches, or, where its code holds
 *  runs of both, the span keeps its fence and its code goes on the new item's first line as GFM
 *  reads it, each line ending in it written as one space and each column of a later line past
 *  its containers' kept, so GFM reads the editor's code span there (`newItemCodeSpan`). Where
 *  the new marker keeps the blanks after the caret as its padding, words typed at the caret take
 *  their width off the new item's content column, so each code span of the new item's words that
 *  goes on past its line goes on that line, its fence kept, written so too (`codeOnOneLine`), and
 *  GFM reads the editor's code there before and after words are typed.
 *  At the start of a later paragraph that the item holds right among its own blocks
 *  (`laterParagraph`), the new item takes that paragraph and every block after it: its marker
 *  goes in place of the quotes and indent before the paragraph's first line, and the item keeps
 *  everything before the caret, its earlier paragraphs included. An empty item, one that holds
 *  nothing beyond its marker line, is `emptyItemPlan`'s. Any other empty item that holds blocks
 *  splits, with a new empty item before it, as the editor's Enter splits it: also where it is the
 *  last of its sublist, and where a line of markers alone right under an item's words supplies it
 *  (difference (2) of R7), since the editor holds such an item where its own Tab wrote that line,
 *  and the text cannot show which line Tab wrote. The plan names its intent
 *  (`NewlineIntent`), and the one contract judges it and its other forms (`checkedNewline`). A
 *  list item line is a line of the item's own paragraph only: undefined on a line of a heading, a
 *  quote, a table or code inside the item, its marker line included where that block starts
 *  there, as `- # Title`, `- > a b`, `- ```js` or `- | a | b |` (`blockLines`): there the
 *  newline is the browser's own, as outside a list. Undefined too after item 999999999, the
 *  largest number CommonMark reads, and where the split of a mark, with more than spaces and
 *  tabs after the caret on its line, would leave the mark nothing but blanks on one side: there
 *  the newline is the browser's own, whose line break leaves no blank line in the mark. Where
 *  `join` is false, a split at the end of the words writes no sublist's marker on the new marker
 *  line, which goes on a line of its own (`ownLine`). */
function newlinePlan(
  text: string,
  caret: number,
  join = true
): NewlinePlan | "unchanged" | undefined {
  const located = newlineItem(text, caret);
  if (located === undefined) return undefined;
  const { found, head, lead, nodes, offset, paragraph, start, tree } = located;
  const end = blockEnd(text, found.item);
  if (end === undefined) return undefined;
  if (head.empty && end <= head.end) return emptyItemPlan(text, start, found, head);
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
    return {
      caret: words + 4,
      edits: [{ end: words + 3, start: words + 3, text: " " }],
      intent: { kind: "box", words },
    };
  }
  // Where the item's lines hold a `|`, the lines of the new item's words can read as a table's
  // rows after the key where they read as none before it (`rows`). Only such an item can hold a
  // table, which the box's reading of the text holds (`tree`).
  const table = text.slice(start, end).includes("|") ? tree : undefined;
  // After 999999999 the newline is the browser's own (`nextMarker`).
  const nextToken = nextMarker(head.token);
  if (nextToken === undefined) return undefined;
  let token = nextToken;
  let { marks, place } = splitMarks(
    text,
    nodes,
    unitEdge(text, nodes, offset, lineEndAt(text, offset))
  );
  let completed = completedBreakRun(text, nodes, place);
  if (completed !== undefined && completed.place !== place) {
    ({ marks, place } = splitMarks(text, nodes, completed.place));
    // A link that closes right after the run takes the split past it, and keeps the run.
    if (place !== completed.place) completed = undefined;
  }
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
  // Where GFM and the editor start those words, at which the caret of a split at their start
  // ends: right after the one blank that ends a task's box, so blanks after that one stay in the
  // words, after what is typed there.
  const startOfWords =
    box === undefined ? boxEnd : Math.min(boxEnd, words + box.trimEnd().length + 1);
  // A task's box alone on its marker line stays with its item where the split is at the item's
  // start: before later content of the item (difference (3)), and before the item's words that
  // open on the next line, at their start.
  const keptBox = box !== undefined && (blankMarkerLine || place === opening);
  const inner = marks.at(-1);
  const closing = marks
    .map((mark) => (mark.code ? mark.close : relocatedClose(text, mark.wordsEnd, mark.end)))
    .reverse();
  const closers = closing.join("");
  const openers = marks.map((mark) => mark.open).join("");
  // Every blank at a split inside a link stays inside its brackets: the link and
  // the marks around it close after the blanks before the split and open again before those after
  // it, and the marks inside the link close before them and open again after them, as strong,
  // emphasis and strikethrough close after no blank and open before none. Without a link, every
  // mark is inside.
  const linkAt = marks.findIndex((mark) => !mark.flanking && !mark.code);
  const linkOpeners = marks
    .slice(0, linkAt + 1)
    .map((mark) => mark.open)
    .join("");
  const innerClosers = closing.slice(0, marks.length - 1 - linkAt).join("");
  const linkClosers = closers.slice(innerClosers.length);
  // The split stands on the line that holds its place: the caret's line, or, for a caret in the
  // closing delimiter of a mark that goes on past that line, as a link's title or destination on
  // the next line, the line where the mark ends, so the mark stays whole in the item.
  const lineEnd = lineEndAt(text, place);
  const atEnd = /^[ \t]*$/.test(text.slice(place, lineEnd));
  const emptyBox =
    box === undefined
      ? ""
      : atEnd || keptBox || place <= boxEnd
        ? "[ ] "
        : `[ ]${box.slice(3) || " "}`;
  // Whether the words the key splits, a paragraph's or a heading's, go on past the split's line:
  // a backslash right before the line's end is a hard break only there, as in a heading underlined
  // on a later line, and a word at the end of their last line (`closingPlace`).
  const wordsEnd =
    paragraph?.type === "paragraph" || paragraph?.type === "heading"
      ? paragraph.position?.end.offset
      : undefined;
  const paragraphEnd = wordsEnd ?? lineEnd;
  const goesOn = paragraphEnd > lineEnd;
  const runEnd = wordsRunEnd(found.item, paragraph, paragraphEnd);
  // Where the split leaves the marker line nothing after its marker that it held before: at the
  // start of its words, where it holds no box. Dispatch's readers must read the empty item left
  // there as that item, not as a thematic break (`emptiedLine`).
  const emptied = box === undefined && !atEnd && place <= boxEnd;
  const atStart = blankMarkerLine || place <= (opening ?? boxEnd);
  // CommonMark counts the kept item on from the new empty item; its source number need not
  // gain a digit and move an otherwise untouched supplied line to another content column.
  if (atStart && token.length > head.token.length) {
    const after = text.indexOf("\n", paragraphEnd) + 1;
    if (after > 0 && isEmptyItemChain(text, after)) token = head.token;
  }
  const leftLine = emptied ? emptiedLine(text, start, found, head, lead) : NO_LINE_EDITS;
  if (leftLine.bullet !== undefined) token = leftLine.bullet;
  // A marker holding words keeps the reader's content column; an empty marker takes one space.
  const padding = " ".repeat(atEnd ? 1 : Math.max(1, head.width - token.length));
  // The start of a later paragraph the item holds right among its own blocks, not its first.
  const laterStart =
    paragraph?.type === "paragraph" &&
    paragraph !== found.item.children[0] &&
    place <= (paragraph.position?.start.offset ?? place);
  let intent: Extract<NewlineIntent, { readonly kind: "split" }> = {
    bare: atEnd && !atStart,
    box: box !== undefined,
    item: head.at,
    kind: "split",
    lead: lead.length,
    start: atStart,
    words: paragraph?.type === "paragraph" ? paragraph.position?.start.offset : undefined,
  };
  const newMarker = `\n${lead}${token}${padding}`;
  const oldWidth = head.width;
  const newHead = newMarkerReading(text, head, lead, token, padding);
  const newWidth = newHead.width;
  let writtenWidth = newWidth;
  // The edits of the line the split leaves before its marker's end, which come first.
  const edits: SourceEdit[] = [...leftLine.edits];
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
  // Where the split marks open again on a later line, each with its opening delimiters.
  let reopens: SourceEdit[] = [];
  // Where the words start on each line of the paragraph under the new item's first line that no
  // table held as a row under its header before the key (`rowsOutsideTables`): such a line can
  // read as a table's delimiter row after it.
  let rows: readonly number[] = [];
  // The escape of the words the new item's content opens with, which GFM would read as block
  // syntax there (`blockSyntaxEscape`, `continuationEscape`), or how a code span they open with is
  // written so that its fence opens no fenced code there (`newItemCodeSpan`).
  const escapes: SourceEdit[] = [];
  let lineCaret: number;
  // Where the caret ends in the text before the key, where a later line it stands on can move.
  let wordsCaret: number | undefined;
  // Whether the split item's marker is the first on its line, which it then keeps as its own.
  const ownLine = head.split === undefined;
  // Whether the new empty item goes above the split item's marker line, at the start of the words
  // that line holds: the item keeps that line and every line after it under the lines above them.
  const aboveWords = !keptBox && !atEnd && place <= boxEnd && ownLine;
  if (keptBox || aboveWords) {
    // A new empty item goes above the split item, at the start of its words or above a task's box
    // that its item keeps (`keptBox`): its line is the item's indent as spaces (`lead`), its
    // marker, one space and, for a task, an unchecked box and one space, as the editor's Enter
    // writes one. The split item's own line keeps its bytes under it, a task's box and tabs among
    // them, but for a number that counts on: only one that gains a digit takes the padding that
    // keeps the content column, so the lines after it stay. Where other markers
    // share that line, they stay with the new empty item, and the split item's marker goes on a
    // line of its own after `lead`.
    const tokenEnd = head.at + head.token.length;
    const prefix = ownLine ? text.slice(start, head.at) : lead;
    const kept = text.slice(tokenEnd, words);
    const keepsPadding = newMarkerReading(text, head, lead, token, kept).width === oldWidth;
    if (keepsPadding) writtenWidth = oldWidth;
    const written = keepsPadding ? kept : padding;
    const above = ` ${emptyBox}\n${prefix}${token}${written}`;
    const indent = ownLine && prefix !== lead ? lead : undefined;
    if (indent !== undefined) {
      // One edit for each run between the quotes' `>`, as `writeLine` writes a line, so that
      // read-back maps each quote to its new place.
      const runs = indent.split(">");
      let from = start;
      for (const [index, was] of prefix.split(">").entries()) {
        if (was !== runs[index])
          edits.push({ end: from + was.length, start: from, text: runs[index] });
        from += was.length + 1;
      }
    }
    // A first space after the marker stays where it is.
    const same = kept.startsWith(" ") ? 1 : 0;
    edits.push({ end: words, start: tokenEnd + same, text: above.slice(same) });
    const moved = (indent ?? prefix).length - prefix.length + above.length - kept.length;
    intent = { ...intent, lead: prefix.length };
    if (blankMarkerLine) {
      const spaced = needsSpaceAt(text, head, head.end);
      if (spaced) edits.push({ end: head.end, start: head.end, text: " " });
      lineCaret = head.end + moved + (spaced ? 1 : 0);
    } else if (keptBox) {
      // The caret ends at the start of the item's words, past their marks' opening delimiters,
      // once the later lines move (`wordsCaret`), on the line after the marker the key writes.
      wordsCaret = afterOpeners(text, nodes, place);
      lineCaret = wordsCaret + moved;
      const marker = tokenEnd + above.length - `${token}${written}`.length;
      intent = { ...intent, lead: marker - (lineStart(text, place) + above.length - kept.length) };
    } else {
      lineCaret = afterOpeners(text, nodes, startOfWords) + moved;
    }
  } else if (atEnd) {
    let closed = 0;
    if (inner !== undefined) {
      const { backslash, cut } = closingPlace(text, nodes, inner.wordsStart, place, inner.flanking);
      // With no words of the mark before the caret but blanks, the editor's caret stands before
      // the mark.
      if (cut === inner.wordsStart) return newlinePlan(text, inner.start);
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
        // the words typed go in the link. A hard break there, two spaces or more before the line
        // break that the caret stands before or among, is no space: the editor's new item starts
        // with the break (`endWordsAt`).
        if (/^ {2,}$/.test(text.slice(cut, lineEnd))) return endWordsAt(text, cut, backslash, next);
        const close = `${text.slice(next, inner.end)}${closers.slice(closing[0].length)}`;
        const line = `${backslash}${close}${newMarker}${emptyBox}${openers} `;
        edits.push({ end: next, start: cut, text: line });
        const shift = newWidth - oldWidth;
        shiftLaterLines(text, head, end, found.item, shift, found.quotes, edits, false, next);
        return { caret: cut + line.length - 1 + leftLine.shift, edits, intent };
      }
      // A link keeps the blanks before the caret that GFM reads as words inside its brackets, past
      // the closing delimiters of the marks inside it, and opens again before the next line's
      // blanks, where those marks open after them.
      const linkEnd =
        linkClosers === "" ? cut : cut + text.slice(cut, place).replace(/[ \t]+$/, "").length;
      const linkNext = linkOpeners === "" ? next : wordsAfterLine(text, lineEnd, /^\r?/);
      reopens =
        linkNext === next
          ? [{ end: next, start: next, text: openers }]
          : [
              { end: linkNext, start: linkNext, text: linkOpeners },
              { end: next, start: next, text: openers.slice(linkOpeners.length) },
            ];
      if (linkEnd === cut) {
        edits.push({ end: cut, start: cut, text: `${backslash}${closers}` });
      } else {
        edits.push(
          { end: cut, start: cut, text: `${backslash}${innerClosers}` },
          { end: linkEnd, start: linkEnd, text: linkClosers }
        );
      }
      closed = backslash.length + closers.length;
    }
    // An empty marker line splits where its words would start, before the later blocks.
    const { place: split, sublist } = blankMarkerLine
      ? { place: words, sublist: undefined }
      : newItemPlace(text, head, end, found.quotes, lineEnd);
    // A sublist whose first item cannot interrupt a paragraph would join the words typed on a
    // new marker line of its own (`newItemPlace`). Where CommonMark reads that sublist
    // (`sublistAt`), its first marker instead shares the new item's line, after the source blank
    // lines, right after the new marker and its one space, at the new item's content column.
    // Each item of the sublist moves to that column, and its later lines as far as its content,
    // as Shift+Tab moves the items it adopts (`moveItem`), so items written further left or right
    // stay in it; a lazy line moves as far as its blanks allow and stays more of its paragraph.
    // The blocks after the sublist move by the new content column minus the old one's
    // (`shiftLaterLines`), so they stay in the new item. A join can still put a later block in
    // another holder, so the plan also holds the form with the new marker on a line of its own,
    // right above the sublist, which moves as the other blocks do (`ownLine`, unless `join`). A
    // task's new box would make the inner marker words, so it gets a line of its own after the
    // source blank lines and a blank line after its box, as before any other later content.
    const list =
      !join || sublist === undefined || box !== undefined
        ? undefined
        : sublistAt(found.item, sublist.at);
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
          // far as its content does. The new marker took the place of the whole indent before
          // that marker, the columns a tab holds past the split item's content column included, a
          // piece with no byte at the marker's start, so only the pieces after the marker are
          // written.
          const tokenEnd = itemHead.at + itemHead.token.length;
          writeLine(sourceLine(text, itemHead.at), 0, itemHead.at, edits, tokenEnd);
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
        reopens.length === 0 &&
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
    // Where other markers share the marker line, the new empty item keeps the split item's marker
    // after them, with one space, and for a task an unchecked box and one space, as the editor's
    // Enter writes one, and the words, a task's box with them, go on after the new marker on a
    // line of their own. A first space after the marker stays where it is.
    const tokenEnd = head.at + head.token.length;
    const spaced = text[tokenEnd] === " ";
    const from = spaced ? tokenEnd + 1 : tokenEnd;
    const line = `${spaced ? "" : " "}${emptyBox}${newMarker}`;
    edits.push({ end: words, start: from, text: line });
    lineCaret = line.length + afterOpeners(text, nodes, startOfWords) - (words - from);
  } else if (laterStart) {
    // The new marker takes the place of the quotes and indent before the paragraph's first line,
    // so the paragraph and every block after it go to the new item, and the item keeps everything
    // before them. A task's new box goes after the marker, as for any split inside the words.
    const lineFrom = lineStart(text, place);
    const opened = `${lead}${token}${padding}${emptyBox}`;
    edits.push({ end: place, start: lineFrom, text: opened });
    lineCaret = lineFrom + opened.length + afterOpeners(text, nodes, place) - place;
    if (box === undefined) {
      const at = blockSyntaxEscape(text.slice(place, lineEnd), `${token}${padding}`);
      escapes.push(...openingSyntaxEdits(text, nodes, place, at));
    }
  } else {
    // The editor's caret stands before the blanks after it, at the start of the new item's
    // words, so the blanks go after the new marker, and after a task's new box, and the caret
    // ends before them. GFM's flanking rules use Unicode whitespace, unlike list padding, which
    // uses only spaces and tabs: micromark, which reads the box's text as the Proof editor does,
    // takes it as JavaScript's `\s` (`unicodeWhitespace`,
    // https://github.com/micromark/micromark/blob/main/packages/micromark-util-character/dev/index.js),
    // which `trimEnd` trims too. Strong, emphasis and strikethrough close before the whitespace
    // before the caret and reopen after the whitespace after it; a link keeps every blank there
    // inside its brackets, the marks inside it closing before the blanks and opening after them,
    // and a code span keeps all of it. After a task's new box all of it is words and moves
    // nothing. After a marker, leading spaces and tabs outside a link stay where the parser reads
    // them as wider padding, and later blocks move by that parsed column. Where those blanks would
    // instead open code, they go; Unicode whitespace stays as words before the reopened marks. At
    // the start of a later line, the line break the split takes the place of (`breakAt`) and the
    // spaces and tabs CommonMark drops around it are the split point, which no link keeps. Each
    // slice read here but the words before that line break lies on the split's line, so none
    // holds a line break.
    let cut = place;
    // A backslash that ends the marks' words before the caret, which mid-line is one of the words
    // and no hard break, keeps a second one before the closing delimiters (`loneBackslashEnds`).
    let backslash = "";
    let carried: string | undefined;
    const blanks = inner?.code
      ? ""
      : ((inner === undefined ? /^[ \t]*/ : /^\s*/).exec(text.slice(place, lineEnd))?.[0] ?? "");
    const resume = place + blanks.length;
    // At the start of the words of a later line of the paragraph, the editor's caret stands after
    // the line break, which it holds as a space of the words, and the split leaves that space at
    // the end of the item's words. So the split stands where that line break is (`breakAt`): the
    // new marker line takes its place, with the quotes and indent after it and the whitespace
    // before it, and the words before it end, and their marks close, as at the end of their line
    // (`closingPlace`), but before a run of hard breaks there, which stays (`completedBreakRun`).
    // No line of nothing but blanks stays in the item, which would part its paragraph. A code
    // span keeps its blanks, its line break among them, but for one whose closing delimiter of
    // three or more backticks would open fenced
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
    if (completed !== undefined) {
      // A break inside a link stays inside it, and the link, with the marks around it, closes
      // after the run; the marks inside the link close before the run, as every mark does where
      // no link holds it, and an empty inline link then goes after the run. The whitespace those
      // marks cannot close after stays before the run, outside them.
      const run = completed.start;
      const left = splitMarks(text, nodes, run);
      const link = marks.find((mark) => !mark.flanking && !mark.code && mark.wordsStart <= run);
      const linkAt = link === undefined ? -1 : left.marks.findIndex((m) => m.start === link.start);
      // A link whose words the run opens holds it, though the run's start stands before the link.
      const opened = link !== undefined && linkAt === -1;
      const before = link === undefined ? left.marks : opened ? [] : left.marks.slice(linkAt + 1);
      const from = opened ? run : left.place;
      const last = before.at(-1);
      const closing =
        last === undefined
          ? undefined
          : closingPlace(text, nodes, last.wordsStart, from, last.flanking);
      cut = closing?.cut ?? from;
      const close = (each: typeof marks) =>
        each
          .map((mark) => relocatedClose(text, mark.wordsEnd, mark.end))
          .reverse()
          .join("");
      const prefix = sourceLead(sourceLine(text, head.at), words);
      const breaks = completed.spellings.map((spelling) => `${spelling}\n${prefix}`).join("");
      const after = link === undefined ? "[]()" : close(marks.slice(0, marks.indexOf(link) + 1));
      carried = `${closing?.backslash ?? ""}${close(before)}${text.slice(cut, from)}${breaks}${after}`;
    } else if (breakAt !== undefined && inner?.code) {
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
        inner?.flanking ?? false
      );
      // With no words of the mark before the caret but blanks, the editor's caret stands before
      // the mark.
      if (inner !== undefined && closing.cut === inner.wordsStart) {
        return newlinePlan(text, inner.start);
      }
      cut = closing.cut;
      if (inner !== undefined) backslash = closing.backslash;
    } else if (inner !== undefined && !inner.code) {
      const before = text.slice(inner.wordsStart, place);
      if (before.trimEnd() === "" || resume === inner.wordsEnd) return undefined;
      // A link keeps every blank before the caret inside its brackets.
      cut = inner.wordsStart + (inner.flanking ? before.trimEnd() : before).length;
      if (loneBackslashEnds(text, nodes, inner.wordsStart, cut)) backslash = "\\";
    }
    const literal =
      completed === undefined && breakAt === undefined && !inner?.code
        ? literalSplitRun(text, nodes, place)
        : undefined;
    // Where the split stands inside the run, the new item's words open with its escaped rest.
    const escapedRun = literal !== undefined && place < literal[1];
    if (literal !== undefined) {
      cut = literal[0];
      if (escapedRun) {
        escapes.push({
          end: literal[1],
          start: place,
          text: text.slice(place, literal[1]).replace(/[*_~]/g, "\\$&"),
        });
      }
    }
    let literalShift = 0;
    const bracket =
      text[place - 1] === "]" && text[place] === "[" ? literalTextAt(nodes, place - 1) : undefined;
    let bracketEscapes = 0;
    while (text[place - 2 - bracketEscapes] === "\\") bracketEscapes++;
    if (bracket !== undefined && bracketEscapes % 2 === 0) {
      edits.push({ end: place - 1, start: place - 1, text: "\\" });
      literalShift++;
    }
    const literalWords = literalTextAt(nodes, resume);
    const literalEnd = literalWords?.position?.end.offset;
    if (literalEnd !== undefined) {
      const right = text.slice(resume, Math.min(lineEnd, literalEnd));
      const protocol = /^https?:(?=\/\/)/i.exec(right);
      const punctuation =
        protocol === null ? (/^www\./i.test(right) ? 3 : undefined) : protocol[0].length - 1;
      if (punctuation !== undefined) {
        escapes.push({ end: resume + punctuation, start: resume + punctuation, text: "\\" });
      }
    }
    const paddingEnd = /^[ \t]*/.exec(blanks)?.[0].length ?? 0;
    const padded =
      box === undefined && linkAt === -1 && paddingEnd > 0
        ? newMarkerReading(text, head, lead, token, `${padding}${blanks.slice(0, paddingEnd)}`)
        : undefined;
    const keepsBlanks = padded !== undefined && padded.width > newWidth;
    if (keepsBlanks) writtenWidth = padded.width;
    const kept =
      box !== undefined || keepsBlanks || linkAt !== -1 ? blanks : blanks.slice(paddingEnd);
    // At the start of a later line the split takes the place of its line break, and of the spaces
    // and tabs CommonMark drops around it; a link keeps any other blanks before it.
    const before =
      breakAt === undefined
        ? text.slice(cut, place)
        : linkAt === -1
          ? ""
          : text.slice(cut, breakAt).replace(/[ \t]+$/, "");
    const left = literal === undefined ? before : before.replace(/[*_~]/g, "\\$&");
    const leftEnd =
      carried ??
      (literal === undefined
        ? `${backslash}${codeBreak}${innerClosers}${left}${linkClosers}`
        : `${backslash}${codeBreak}${left}${closers}`);
    const line = `${leftEnd}${newMarker}${emptyBox}`;
    // The line the split leaves, which ends at `cut` and then `leftEnd`, can read as block syntax
    // once the words that went on past the caret are gone: a backslash goes before its words there,
    // after the marker on the marker line (`leftLineEscape`).
    const leftFrom = lineStart(text, cut);
    const leftView = lineView(sourceLine(text, leftFrom), found.quotes);
    const lazyLeft =
      leftFrom !== start &&
      (leftView.quotes < found.quotes || leftView.indent < contentIndent(head));
    const escapeAt = leftLineEscape(text, lineWordsAt(cut), cut, leftEnd, lazyLeft);
    if (escapeAt !== undefined) edits.push({ end: escapeAt, start: escapeAt, text: "\\" });
    // A non-code mark cannot open immediately before the remaining whitespace's line break: it
    // opens again at its next words, after each line's quotes and indent and whitespace
    // (`wordsAfterLine`). Where nothing but blanks stands between there and the end of the mark's
    // words, the mark would open again around none: the newline is the browser's own, as where
    // the words after the caret on its line are nothing but blanks.
    const reopenLater = inner !== undefined && !inner.code && resume === lineEnd;
    if (reopenLater) {
      const reopen = wordsAfterLine(text, lineEnd, /^\s*/);
      if (reopen >= inner.wordsEnd) return undefined;
      // A link opens again before the blanks, which it holds, and only the marks inside it there.
      const inside = openers.slice(linkOpeners.length);
      if (inside !== "") reopens = [{ end: reopen, start: reopen, text: inside }];
    }
    // Words typed at the caret take the blanks kept as the new marker's padding off the new item's
    // content column, and each column of a later line of a code span past that column is code:
    // a code span of the new item's words that goes on past its line goes on that line instead,
    // as GFM reads its code, so GFM reads the editor's code before and after words are typed.
    const oneLine = keepsBlanks && !reopenLater ? codeSpansPastLine(text, nodes, resume) : [];
    for (const span of oneLine) escapes.push(codeOnOneLine(text, span, span.start));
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
        codeOpen = `${written.fence}${inner.open.slice(span.run).replace(/\r\n?|\n/g, " ")}`;
        escapes.push(...written.edits);
      }
    }
    const reopened = `${outerOpeners}${codeOpen}`;
    const resumed = `${linkOpeners}${kept}${reopenLater ? "" : reopened.slice(linkOpeners.length)}`;
    edits.push({ end: resume, start: cut, text: `${line}${resumed}` });
    lineCaret = cut + (escapeAt === undefined ? 0 : 1) + line.length + literalShift;
    // With no blank first, the words typed there take the marks the new item's words open with,
    // but the editor's code mark does not reach words typed right before the code. Where the
    // marks open on a later line (`reopenLater`), the kept whitespace holds more than spaces and
    // tabs, so it is never empty. Blanks a link holds follow its opening delimiters, before the
    // caret.
    if (kept === "") {
      lineCaret += outerOpeners.length + afterOpeners(text, nodes, resume) - resume;
    } else {
      lineCaret += linkOpeners.length;
    }
    // With no mark open again and no task's new box before them, the words after the caret stand
    // at the start of the new item's content: the blanks before them, which outside marks hold
    // only spaces and tabs, widen the new marker's padding or go (`blockSyntaxEscape`). A code
    // span they open with whose fence would open fenced code is written so it does not, in place
    // of the backslash (`newItemCodeSpan`), unless it goes on that line already (`oneLine`), whose
    // closing fence then opens none. The escaped rest of a literal run they open with
    // (`escapedRun`) already reads as words.
    if (
      inner === undefined &&
      box === undefined &&
      !escapedRun &&
      !oneLine.some((span) => span.start === resume)
    ) {
      const at = blockSyntaxEscape(text.slice(resume, lineEnd), `${token}${padding}${kept}`);
      if (at !== undefined) {
        escapes.push(...openingSyntaxEdits(text, nodes, resume, at));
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
  // A kept box's later lines, the first line of the item's words among them, move with its marker.
  const after = placedLine ?? joinedEnd ?? (keptBox ? head.end : lineEnd);
  shiftLaterLines(text, head, end, found.item, shift, found.quotes, edits, blankLine, after);
  if (wordsCaret !== undefined) lineCaret = placeAfter(edits)(wordsCaret);
  const { bullet } = leftLine;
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
  // so the moves of those lines go (`newItemCodeSpan`). Where split marks open again on a later
  // line, which happens only where no escape goes in, they open again after any move of that
  // line, a link before that line's blanks and the marks inside it after them (`reopens`).
  // It is never a code span: the split inside words reopens later only outside code, and one at
  // the end of a line's words never falls inside a code span that goes on past the line, which
  // the list keys keep whole (`unitEdge`).
  const added = reopens.length === 0 ? escapes : reopens;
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
  // The item a split at its start leads with the new marker stands under the marker line the key
  // empties, and the items of the sublists a split moves into the new item stand under the new
  // marker line, the first of them where the key writes it with no words, or under the new item's
  // blocks: list markers that open their words, which read as words only where the item's line
  // interrupts a paragraph, keep a backslash (`interruptingWordsEscape`). That interruption
  // context also reaches nested items. Where the new empty item goes above the words on the split
  // item's own line (`aboveWords`), it reaches only the markers that share that line: each later
  // line keeps the lines above it. A sublist whose first marker goes on the new item's line
  // (`joinedEnd`) opens with no such words.
  const blocks: readonly Block[] = found.item.children;
  const splitAt = paragraph === undefined ? -1 : blocks.indexOf(paragraph);
  const shifted: { readonly item: Item; readonly underWords: boolean }[] = [];
  const addShifted = (item: Item, underWords: boolean): void => {
    shifted.push({ item, underWords });
    const visit = (nodes: readonly Block[]): void => {
      for (const block of nodes) {
        if (block.type === "list") {
          for (const child of block.children) addShifted(child, underWords);
        } else if (block.type === "blockquote") {
          visit(block.children);
        }
      }
    };
    visit(item.children);
  };
  if (atStart) {
    addShifted(found.item, false);
  } else if (splitAt !== -1 && joinedEnd === undefined) {
    const next = blocks[splitAt + 1];
    for (const block of blocks.slice(splitAt + 1)) {
      if (block.type !== "list") continue;
      for (const item of block.children) {
        const underMarker = atEnd && block === next && item === block.children[0];
        addShifted(item, !underMarker);
      }
    }
  }
  for (const { item, underWords } of shifted) {
    const itemAt = item.position?.start.offset;
    if (aboveWords && (itemAt === undefined || lineStart(text, itemAt) !== start)) continue;
    const at = interruptingWordsEscape(text, item, found.quotes, underWords);
    if (at === undefined || edits.some((edit) => edit.start <= at && at < edit.end)) continue;
    edits.push({ end: at, start: at, text: "\\" });
    edits.sort((a, b) => a.start - b.start);
  }
  // A changed lazy line can alter a later line's interruption state. Judge paragraph syntax
  // against the whole written item, not a prefix that drops the lines supplying that context. An
  // opening GFM already read as block syntax before the key keeps that reading: the key did not
  // change it, and a backslash would change what Dispatch read there.
  // Literal marker-only paragraph lines that the split moves into the new item need escaping even
  // where Dispatch reads them as words: the box can supply empty items there after their original
  // guard line changes. A new empty item above the split item's words (`aboveWords`) moves none.
  // Their original text nodes, not code-span bytes, establish which markers are literal.
  const openings = paragraphOpeningWords(text, found.item.children, lineStart(text, head.at));
  const splitLine = lineStart(text, place);
  const covered = (words: number) =>
    edits.some(
      (edit) =>
        (edit.start <= words && words < edit.end) ||
        (edit.start === words && edit.end === words && edit.text === "\\")
    );
  for (const { at: words, markers } of openings) {
    if (covered(words)) continue;
    const at = placeAfter(edits)(words);
    const transferredMarkers = markers && !aboveWords && lineStart(text, words) > splitLine;
    if (
      !transferredMarkers &&
      (!escapeChangesBlocks(editedText(text, edits), at) || escapeChangesBlocks(text, words))
    ) {
      continue;
    }
    if (at < lineCaret + leftLine.shift) lineCaret++;
    edits.push({ end: words, start: words, text: "\\" });
    edits.sort((a, b) => a.start - b.start);
  }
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
    const written = editedText(text, edits);
    const tables = fromMarkdown(written, TABLES).children;
    const place = placeAfter(edits);
    const row = pending.find((at) => {
      const line = lineStart(written, place(at));
      const header = tableAt(written, tables, line);
      return header !== undefined && written.indexOf("\n", header) + 1 === line;
    });
    if (row === undefined) break;
    pending = pending.filter((at) => at !== row);
    edits.push({ end: row, start: row, text: "\\" });
    edits.sort((a, b) => a.start - b.start);
  }
  const plan = { caret: lineCaret + leftLine.shift, edits, intent };
  if (joinedEnd === undefined) return plan;
  const own = newlinePlan(text, caret, false);
  if (typeof own !== "object") throw new Error("The own-line form of a join has no plan");
  return { ...plan, ownLine: { caret: own.caret, edits: own.edits } };
}

/** The newline key's edit: the plain form the plan writes, or another of its forms, where the one
 *  contract passes one (`checkedNewline`); an edit that changes nothing where the key means to
 *  change nothing (`newlinePlan`) or where none passes in one of R7's refusals; undefined where the
 *  newline is the browser's own. Throws, naming the case, where no form passes outside them. */
export function listNewlineEdit(text: string, caret: number): NewlineEdit | undefined {
  const plan = newlinePlan(text, caret);
  if (plan === undefined) return undefined;
  if (plan === "unchanged") return { caret, end: caret, start: caret, text: "" };
  return checkedNewline(text, plan, caret);
}
