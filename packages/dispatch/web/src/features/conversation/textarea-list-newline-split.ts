import { boxBlocks, sourceLine } from "./textarea-list-box-reading";
import { editedText, type SourceEdit } from "./textarea-list-edits";
import {
  afterOpeners,
  closingPlace,
  delimiterAt,
  escapedRun,
  joinedRun,
  type Mark,
  splitMarks,
  trailingBreakAt,
  wordsAt,
} from "./textarea-list-inline";
import {
  contentIndent,
  holdsWords,
  interruptsParagraph,
  type ListMarker,
  labelBeforeMarker,
  lineColumn,
  marker,
  markerLine,
  newMarkerColumns,
  quotedBlankLine,
} from "./textarea-list-marker";
import { itemDepth, markerLineEnd, moveItem, shiftLines, writeLine } from "./textarea-list-move";
import { rowsOutsideTables } from "./textarea-list-newline-escapes";
import { markSplit } from "./textarea-list-newline-mark-split";
import {
  lengthened,
  type SplitContext,
  type SplitForm,
  type SplitOutcome,
  splitDelimiters,
  wordsAfterLine,
} from "./textarea-list-newline-split-context";
import { needsSpaceAt } from "./textarea-list-place";
import { type Item, type List, lineStart, lineView } from "./textarea-list-reading";
import { blockEnd } from "./textarea-list-tree";

/**
 * The newline key's split of a list item: the branches that write the split at the start of the
 * item's words, among markers that share the marker line, at the start of a later paragraph and at
 * the end of the words.
 */

/** A new empty item goes above the split item, at the start of its words, or above a task's box
 *  that its item keeps (`keptBox`): its line is the item's indent as spaces (`lead`), its marker,
 *  one space and, for a task, an unchecked box and one space, as the editor's Enter writes one.
 *  The split item's own line keeps its bytes under it, a task's box and tabs among them, but for a
 *  number that counts on: only one that gains a digit takes the padding that keeps the content
 *  column, so the lines after it stay. Where other markers share that line, they stay with the
 *  new empty item, and the split item's marker goes on a line of its own after `lead`.
 *
 *  On a blank marker line of an item that holds more but no words on the next line, the new item
 *  goes above the kept content, as a task leaves an unchecked empty task above its kept box, with
 *  a space after each box where none followed it (`needsSpaceAt`). It does so too above a box
 *  alone on its marker line before the item's words on the next line, and the caret stays after
 *  the kept box, at the start of those words, past their marks' opening delimiters, once the
 *  later lines move (`wordsCaret`). Markdown cannot write the editor's task with an empty first
 *  paragraph before its later paragraph, so that box and its blank lines stay as written until
 *  words typed after it make it the task the editor holds. At the start of the words the marker
 *  line holds, the caret ends there, past their marks' opening delimiters. */
export function splitAboveWords(text: string, context: SplitContext): SplitOutcome {
  const {
    blankMarkerLine,
    emptyBox,
    head,
    keptBox,
    lead,
    leftLine,
    newWidth,
    nodes,
    oldWidth,
    ownLine,
    padding,
    place,
    start,
    startOfWords,
    token,
    words,
  } = context;
  let { intent } = context;
  let writtenWidth = newWidth;
  const edits: SourceEdit[] = [...leftLine.edits];
  let lineCaret: number;
  let wordsCaret: number | undefined;
  const { tokenEnd } = head;
  // A footnote's label stays on its own line, with the new empty item: the split item's line under
  // it takes the definition's indent (`lead`), so no second definition starts there.
  const labeled = labelBeforeMarker(text, start, head);
  const prefix = ownLine && !labeled ? text.slice(start, head.at) : lead;
  const kept = text.slice(tokenEnd, words);
  // A task's box on the line after a bare marker comes up onto the new marker line, as the editor
  // writes a task, so the line break before it is no padding to keep. Past four columns, as a tab
  // can reach after a number that gains a digit, CommonMark puts the content one column after the
  // marker, and the words would stand as indented code, so the padding is written anew there.
  const opened = `${prefix}${token}`;
  const columns =
    lineColumn(`${opened}${kept}`, opened.length + kept.length) - lineColumn(opened, opened.length);
  const keepsPadding =
    !kept.includes("\n") && columns <= 4 && newMarkerColumns(lead, token, kept).width === oldWidth;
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
    wordsCaret = afterOpeners(text, nodes, place);
    lineCaret = wordsCaret + moved;
    const marker = tokenEnd + above.length - `${token}${written}`.length;
    intent = { ...intent, lead: marker - (lineStart(text, place) + above.length - kept.length) };
  } else {
    lineCaret = afterOpeners(text, nodes, startOfWords) + moved;
  }
  return {
    form: {
      edits,
      escapes: [],
      intent,
      lineCaret,
      openings: { rows: [] },
      reopens: [],
      wordsCaret,
      writtenWidth,
    },
    kind: "form",
  };
}

/** Where other markers share the marker line, at the start of the split item's words, the new
 *  empty item keeps the split item's marker after them, with one space, and for a task an
 *  unchecked box and one space, as the editor's Enter writes one, and the words, a task's box with
 *  them, go on after the new marker on a line of their own, after those markers' columns as
 *  spaces. A first space after the marker stays where it is. */
export function splitAtMarkers(text: string, context: SplitContext): SplitOutcome {
  const { emptyBox, head, intent, leftLine, newMarker, newWidth, nodes, startOfWords, words } =
    context;
  const edits: SourceEdit[] = [...leftLine.edits];
  const { tokenEnd } = head;
  const spaced = text[tokenEnd] === " ";
  const from = spaced ? tokenEnd + 1 : tokenEnd;
  const line = `${spaced ? "" : " "}${emptyBox}${newMarker}`;
  edits.push({ end: words, start: from, text: line });
  return {
    form: {
      edits,
      escapes: [],
      intent,
      lineCaret: line.length + afterOpeners(text, nodes, startOfWords) - (words - from),
      openings: { rows: [] },
      reopens: [],
      writtenWidth: newWidth,
    },
    kind: "form",
  };
}

/** At the start of a later paragraph that the item holds right among its own blocks
 *  (`laterParagraph`), the new item takes that paragraph and every block after it: its marker goes
 *  in place of the quotes and indent before the paragraph's first line, and the item keeps
 *  everything before the caret, its earlier paragraphs included. A task's new box goes after the
 *  marker, as for any split inside the words. */
export function splitLaterParagraph(text: string, context: SplitContext): SplitOutcome {
  const { box, emptyBox, intent, lead, leftLine, newWidth, nodes, padding, place, token } = context;
  const edits: SourceEdit[] = [...leftLine.edits];
  const lineFrom = lineStart(text, place);
  const opened = `${lead}${token}${padding}${emptyBox}`;
  edits.push({ end: place, start: lineFrom, text: opened });
  return {
    form: {
      edits,
      escapes: [],
      intent,
      lineCaret: lineFrom + opened.length + afterOpeners(text, nodes, place) - place,
      openings: {
        newWords: box === undefined ? { at: place, marker: `${token}${padding}` } : undefined,
        rows: [],
      },
      reopens: [],
      writtenWidth: newWidth,
    },
    kind: "form",
  };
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
 *  for a task's new item, whose box would make that marker words (`splitAtEnd`). */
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
    if (holdsWords(text, at, quotes, head.definitions)) {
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

/** The newline key at the end of a link's words on a line of an item's words, the marker line or
 *  a later one, where two or more spaces end the line, a hard break, with the caret before them
 *  or among them, and the link goes on past it with nothing but blanks: from `from`, where its
 *  words end, to `closer`, where its closing delimiter starts, and nothing but blanks follows the
 *  link in the paragraph. Only a link or a full reference link holds such words, which a flanking
 *  mark cannot end with. The editor's caret stands before the break there, and its Enter leaves
 *  the new item the hard break alone, which GFM reads as no words and Markdown cannot write, so
 *  the link's words end at `from`, with `backslash` and its closing delimiter right after them,
 *  and the key splits after the link, on the line it now closes on: the new item starts after the
 *  link and holds nothing. A browser's newline at the caret would leave a blank line inside the
 *  link, and with it the link's delimiters as words. */
function endWordsAt(from: number, backslash: string, closer: number): NonNullable<SplitOutcome> {
  return {
    at: from + backslash.length,
    join: { end: closer, start: from, text: backslash },
    kind: "join",
  };
}

/** The newline key before or among the spaces of a hard break, from `start` to `end`, the line's
 *  end, where the editor's new item opens with that break, which spaces cannot write on a marker
 *  line: the break written as a backslash after `backslash`, and the place right before it, where
 *  the key splits in the text that writes as before a break written so (`join`). Where the place
 *  rule moves a caret at that place there (`splitMarks`), as where the backslash lets a literal
 *  run of `*`, `_` or `~` right before it, among the words of `context`, open a mark with a later
 *  run, a mark the blank kept it from opening, that run is escaped first, and the key splits in
 *  the text that writes at the break again, as the place rule reads the text before the key:
 *  escaped, the run reads as the same words. The split leaves the run at the end of the split
 *  item's words, apart from that later run, so it keeps the escape only where the closing
 *  delimiters written after it would read it otherwise there (`markSplit`), and else the key
 *  writes it as the person did (`unescaped`). */
function breakJoin(
  text: string,
  { nodes, runs }: Pick<SplitContext, "nodes" | "runs">,
  start: number,
  end: number,
  backslash = ""
): NonNullable<SplitOutcome> {
  const join = { end, start, text: `${backslash}\\` };
  const at = start + backslash.length;
  const delimiter = delimiterAt(text, start - 1);
  const run = delimiter === undefined ? undefined : joinedRun(text, nodes, start, delimiter, true);
  if (run === undefined) return { at, join, kind: "join" };
  const joined = editedText(text, [join]);
  if (splitMarks(joined, wordsAt(boxBlocks(joined), at), at).place === at) {
    return { at, join, kind: "join" };
  }
  const escaped = escapedRun(text, run);
  const kept = markSplit(text, nodes, runs, {
    after: "",
    before: "",
    cut: start,
    innerAfter: "]",
    innerBefore: "[",
    marks: splitMarks(text, nodes, start).marks,
    openingEscaped: false,
    resume: end,
  }).leftEdits.every((edit) => edit.end <= run[0] || edit.start >= run[1]);
  return {
    at: start + escaped.text.length - (run[1] - run[0]),
    join: escaped,
    kind: "join",
    unescaped: kept,
  };
}

/** The list `item` holds whose first item's marker stands at `at` in `text`, as the sublist after
 *  any of the item's own paragraphs that `newItemPlace` finds; undefined anywhere else, as where
 *  that marker stands in code. */
function sublistAt(item: Item, at: number): List | undefined {
  return item.children.find(
    (block): block is List => block.type === "list" && block.position?.start.offset === at
  );
}

/** The line that starts at `at`, after the line the newline key ends with a new marker line with no
 *  words, goes on with the paragraph the key splits, so it is the first line of the new item's
 *  paragraph, whose content column is one past the new marker, `width` columns past the indent of
 *  the item whose marker `head` reads inside `quotes` quotes. Where it lacks one of the item's
 *  quotes or footnote definitions' prefixes, or stands left of the item's content column, it moves
 *  to that column, and anywhere else it stays, `shift` columns further (`shiftLaterLines`). Four or
 *  more columns past the new item's content column, it would be indented code, so it goes at that
 *  column instead, after its quotes, its indent, which is no word, dropped: CommonMark drops a
 *  paragraph line's leading spaces and tabs, in the box's text and in the editor's, and the line
 *  keeps every word it had. Returns `at` where it writes the line there, which `shiftLaterLines`
 *  then leaves. */
function placeContinuation(
  text: string,
  head: ListMarker,
  width: number,
  shift: number,
  quotes: number,
  at: number,
  edits: SourceEdit[]
): number | undefined {
  const source = sourceLine(text, at);
  const indent = lineView(source, quotes, head.definitions);
  // The new item's content column, one past its marker on a line that holds no words.
  const itemColumn = head.indent + width;
  if (
    indent.quotes < quotes ||
    indent.definitions < head.definitions ||
    indent.indent < contentIndent(head) ||
    indent.indent + shift < itemColumn + 4
  ) {
    return undefined;
  }
  // A paragraph's leading blanks may span both item indentation and a text-level prefix.
  writeLine(source, itemColumn - indent.indent, source.contentStart, edits);
  return at;
}

/** What a split at the end of the words writes before its new marker line, once the marks the
 *  caret stands in close there (`closeMarksAtEnd`): the edits of the marker line it empties and of
 *  those marks (`edits`), where the marks open again (`reopens`), the changes it makes to the
 *  person's bytes of the new item's words (`escapes`), how many characters the key puts in before
 *  the line break (`closed`), and where the new marker line goes (`split`). */
interface EndSplit {
  readonly edits: readonly SourceEdit[];
  readonly reopens: readonly SourceEdit[];
  readonly escapes: readonly SourceEdit[];
  readonly closed: number;
  readonly split: number;
}

/** How the marks the caret stands in at the end of the words close there: their closing edits,
 *  where they open again, the changes to the new item's words and how many characters the key
 *  puts in before the line break (`closed`), or the outcome where the split goes elsewhere. */
type MarksAtEnd =
  | ({ readonly kind: "closed" } & Omit<EndSplit, "split">)
  | NonNullable<SplitOutcome>;

/** The marks the caret stands in at the end of the words (`MarksAtEnd`). A mark that goes on past
 *  the line closes at the end of its words there and opens again where the new item's words start,
 *  on the next line. A link closes and opens beside any whitespace, so there it keeps the Unicode
 *  whitespace that ends its words on the line, as the editor's link does, and opens again at its
 *  next character that is no space or tab. Where only spaces and tabs, which CommonMark drops at a
 *  line's end, stand before the caret in the link's words, the editor's caret stands before the
 *  link, and the key splits there (`replan`); where only spaces, tabs and the line break stand
 *  after it, the link's words take in that line break (`linkOverLineBreak`). Where marks close
 *  before the caret, an unescaped backslash that ends their words gets a second one, so it escapes
 *  no closing delimiter, also at the end of the paragraph's last line, where a backslash is no hard
 *  break but a word (`closingPlace`). Outside every mark, and inside marks whose words go on past
 *  the line, where the caret stands before or among two or more spaces that are a hard break, the
 *  editor's caret stands before the break, and its new item's words open with it, which spaces
 *  cannot write on a marker line: the key writes the break as a backslash and splits right before
 *  it, as before a break written so (`join`, `trailingBreakAt`, `breakJoin`). The closing and
 *  opening delimiters, and the changes to the person's delimiters beside them, are `markSplit`'s,
 *  from the cut and the next line's words, as for a split inside the words: those before the cut
 *  go in with the closing delimiters, those after it among the escapes. */
function closeMarksAtEnd(text: string, context: SplitContext): MarksAtEnd {
  const { inner, lineEnd, linkAt, marks, nodes, place, runs } = context;
  if (inner === undefined) {
    const spaces = trailingBreakAt(text, nodes, place);
    if (spaces !== undefined) return breakJoin(text, context, spaces.start, spaces.end);
    return { closed: 0, edits: [], escapes: [], kind: "closed", reopens: [] };
  }
  const flanking = inner.delimiter !== undefined;
  const { backslash, cut } = closingPlace(text, nodes, inner.wordsStart, place, flanking);
  // With no words of the mark before the caret but blanks, the editor's caret stands before the
  // mark.
  if (cut === inner.wordsStart) return { at: inner.start, kind: "replan" };
  // The mark opens again at its next words, after each line's quotes and indent, and after the
  // Unicode whitespace a flanking mark cannot open before.
  const next = wordsAfterLine(text, lineEnd, flanking ? /^\s*/ : /^\r?/);
  // Where the mark's words go on past a hard break of spaces that the caret stands before or
  // among, the editor's new item opens with that break, as outside every mark: the key writes it
  // as a backslash, which a marker line can hold, and splits right before it.
  const spaces = next < inner.wordsEnd ? trailingBreakAt(text, nodes, place) : undefined;
  if (spaces !== undefined) return breakJoin(text, context, spaces.start, spaces.end);
  if (next >= inner.wordsEnd) return linkOverLineBreak(text, context, inner, cut, backslash, next);
  // A link keeps the blanks before the caret that GFM reads as words inside its brackets, past
  // the closing delimiters of the marks inside it, and opens again before the next line's
  // blanks, where those marks open after them.
  const linkEnd = linkAt === -1 ? cut : cut + text.slice(cut, place).replace(/[ \t]+$/, "").length;
  const linkNext = linkAt === -1 ? next : wordsAfterLine(text, lineEnd, /^\r?/);
  // A backslash break that ends the line opens the new item's words, so the right side reads from
  // it: the run after it can pair with the delimiters before it.
  const resume = /^[ \t]*\\$/.test(text.slice(cut, lineEnd)) ? lineEnd - 1 : next;
  const split = markSplit(text, nodes, runs, {
    after: linkEnd < lineEnd ? text[linkEnd] : "",
    before: "",
    cut,
    innerAfter: linkEnd === cut ? "]" : text[cut],
    innerBefore: next > linkNext ? text[next - 1] : "[",
    marks,
    openingEscaped: false,
    resume,
  });
  const { closers, innerClosers, linkClosers, linkOpeners, openers } = splitDelimiters(
    text,
    marks,
    split
  );
  const reopens =
    linkNext === next
      ? [{ end: next, start: next, text: openers }]
      : [
          { end: linkNext, start: linkNext, text: linkOpeners },
          { end: next, start: next, text: openers.slice(linkOpeners.length) },
        ];
  const edits =
    linkEnd === cut
      ? [{ end: cut, start: cut, text: `${backslash}${closers}` }]
      : [
          { end: cut, start: cut, text: `${backslash}${innerClosers}` },
          { end: linkEnd, start: linkEnd, text: linkClosers },
        ];
  return {
    closed: lengthened(split.leftEdits) + backslash.length + closers.length,
    edits: [...split.leftEdits, ...edits],
    escapes: split.rightEdits,
    kind: "closed",
    reopens,
  };
}

/** The split at the end of the words of `inner`, a mark whose words go on past the line with
 *  nothing but its line break, from `cut`, where the words before the caret end, `backslash`
 *  after them, to `next`, where the mark's closing delimiter starts: only a link's words do. The
 *  editor holds that line break as one space of the link's words, so the marks close at the end of
 *  the words, and the new marker line takes the place of the line break, the blanks around it and
 *  the next line's quotes and indent, with the marks open again over one space, right before the
 *  link's closing delimiter: the link's words take in its line break, so its `close` takes in that
 *  line's quotes and indent, and the caret ends before that space. The marks around the link take
 *  their delimiters, and the changes to the person's beside them, from `markSplit`. The item's
 *  later lines move after that delimiter's line. Where two or more spaces that the caret stands
 *  before or among are a hard break, the editor's new item opens with the break: where words
 *  follow the link in the paragraph, the key writes the break as a backslash, `backslash` before
 *  it, which a marker line can hold, and splits right before it, as before a break written so,
 *  and the link opens again in the new item around it (`join`); where nothing follows the link,
 *  the break alone is no words GFM reads, and the new item starts after the link
 *  (`endWordsAt`). */
function linkOverLineBreak(
  text: string,
  context: SplitContext,
  inner: Mark,
  cut: number,
  backslash: string,
  next: number
): NonNullable<SplitOutcome> {
  const { emptyBox, intent, leftLine, lineEnd, marks, newMarker, newWidth, nodes, runs } = context;
  if (/^ {2,}$/.test(text.slice(cut, lineEnd))) {
    if (/^\s*$/u.test(text.slice(inner.end, context.paragraphEnd))) {
      return endWordsAt(cut, backslash, next);
    }
    return breakJoin(text, context, cut, lineEnd, backslash);
  }
  const split = markSplit(text, nodes, runs, {
    after: "",
    before: emptyBox.at(-1) ?? "",
    cut,
    innerAfter: "]",
    innerBefore: "[",
    marks,
    openingEscaped: false,
    resume: next,
  });
  const { closers, closing, openers } = splitDelimiters(text, marks, split);
  const close = `${text.slice(next, inner.end)}${closers.slice(closing[0].length)}`;
  const line = `${backslash}${close}${newMarker}${emptyBox}${openers} `;
  return {
    form: {
      edits: [...leftLine.edits, ...split.leftEdits, { end: next, start: cut, text: line }].sort(
        (a, b) => a.start - b.start
      ),
      escapes: split.rightEdits,
      intent,
      lineCaret: cut + lengthened(split.leftEdits) + line.length - 1,
      openings: { rows: [] },
      reopens: [],
      shiftAfter: next,
      wordsOnMarker: true,
      writtenWidth: newWidth,
    },
    kind: "form",
  };
}

/** The new marker line with no words on a line of its own, at `written.split` (`EndSplit`), with
 *  the caret at its end; a task's new item gets an empty box. The lines the item reads lazily right
 *  after its marker line, which can fall out of the list after a new marker line with no words,
 *  move to the new item's content column inside its quotes (`shiftLaterLines`). Where blank lines
 *  follow the item's marker line and the item goes on after them, the new marker line goes after
 *  them, right before that content, and they keep their bytes, as no line the key writes. A task's
 *  new box keeps an empty first paragraph, with a blank line between the box and that content.
 *
 *  Where the paragraph the key splits goes on past the split's line (`goesOn`), the line after it
 *  opens the new item's content (`placeContinuation`): not after a task's new box, which the
 *  paragraph goes on after. Where a split mark opens again before its words, its opening
 *  delimiters open that line, after the indent the line is written with, and so open no block
 *  there; anywhere else its opening is one the escape pass judges (`newWords`). Its later lines go
 *  on under it, its lazy lines moved to the new item's content column, where GFM can read a line
 *  under the new item's first line as a table's delimiter row though it read the lazy lines as
 *  words (`rows`): `x | y` and `-|-` under `- a | b | c`, which GFM reads as a table in no lazy
 *  lines. */
function ownLineForm(text: string, context: SplitContext, written: EndSplit): SplitForm {
  const { blankMarkerLine, box, emptyBox, found, goesOn, head, intent, lead, lineEnd } = context;
  const { markerLead, newMarker, newWidth, oldWidth, paragraph, runEnd, start, table } = context;
  const { closed, escapes, reopens, split } = written;
  const own: SourceEdit[] = [...written.edits];
  const markerLineAt = (blankMarkerLine ? head.end : split) + closed;
  const line = `${newMarker}${emptyBox}`;
  own.push({ end: split, start: split, text: line });
  // A task's new box keeps an empty first paragraph. Where its marker goes after the blank
  // lines, keep a blank line after the box too, so words typed there cannot join the later
  // paragraph. The caret stays on the box's line, before this added blank line.
  if (box !== undefined && split > lineEnd) {
    const at = split + 1;
    own.push({ end: at, start: at, text: quotedBlankLine(text, start, head) });
  }
  const continues =
    box === undefined && !blankMarkerLine && paragraph?.type === "paragraph" && goesOn;
  const next = text.indexOf("\n", lineEnd) + 1;
  const newWords =
    continues && reopens.length === 0
      ? { at: sourceLine(text, next).contentStart, marker: "" }
      : undefined;
  // The new item's content column past the item's indent, its marker right of the item's own lead
  // where it stands after another (`markerLead`).
  const width = newWidth + markerLead.length - lead.length;
  const shiftAfter = continues
    ? placeContinuation(text, head, width, width - oldWidth, found.quotes, next, own)
    : undefined;
  const rows =
    table !== undefined && goesOn
      ? rowsOutsideTables(text, table, text.indexOf("\n", next) + 1, runEnd)
      : [];
  return {
    edits: own,
    escapes,
    intent,
    lineCaret: markerLineAt + line.length,
    openings: { newWords, rows },
    reopens,
    shiftAfter,
    writtenWidth: newWidth,
  };
}

/** The new marker line at `written.split` (`EndSplit`) that takes the marker of `sublist`'s first
 *  item on its line, right after the new marker and its one space, at the new item's content
 *  column, as in `- - `, which is how the editor writes an item that opens with a sublist: `list`,
 *  which ends at `listEnd`, a sublist whose first item cannot interrupt a paragraph
 *  (`newItemPlace`), an empty item or one numbered other than 1. The caret ends before that
 *  marker, where words typed go on the new item's line and that marker moves under them
 *  (`listTypingEdit`). Each item of the sublist moves to that column with its lines, as Shift+Tab
 *  moves the items it adopts (`moveItem`), so the sublist keeps its items and theirs, wherever each
 *  was written, and the blocks after it move by the new content column minus the old one
 *  (`shiftLaterLines`), so they stay in the new item. Undefined where an item of the sublist has
 *  no marker on its own line or no end. */
function joinedForm(
  text: string,
  context: SplitContext,
  written: EndSplit,
  sublist: ListMarker,
  list: List,
  listEnd: number
): SplitForm | undefined {
  const { found, intent, newHead, newMarker, newWidth } = context;
  const { closed, escapes, reopens, split } = written;
  const joined: SourceEdit[] = [...written.edits];
  joined.push({ end: sublist.at, start: split, text: newMarker });
  // The new item's content column, where each item of the sublist goes.
  const content = newHead.contentColumn;
  for (const [index, item] of list.children.entries()) {
    const itemHead = marker(text, item, found.quotes);
    const itemEnd = blockEnd(text, item);
    if (itemHead === undefined || itemEnd === undefined) return undefined;
    if (index === 0) {
      // The first item's marker follows the new marker on its line; its later lines move as far
      // as its content does. The new marker took the place of the whole indent before that
      // marker, the columns a tab holds past the split item's content column included, a piece
      // with no byte at the marker's start, so only the pieces after the marker are written.
      const end = markerLineEnd(text, item, itemHead);
      writeLine(sourceLine(text, itemHead.at), 0, itemHead.at, joined, itemHead.tokenEnd, end);
      const moved = content + itemHead.width;
      const shift = moved - itemHead.contentColumn;
      const depth = itemDepth(text, itemHead);
      shiftLines(text, itemHead.end, itemEnd, shift, depth, joined, item.children);
    } else {
      const indent = content - itemHead.baseColumn - (itemHead.needsQuoteSpace ? 1 : 0);
      const by = indent - itemHead.indent;
      moveItem(text, item, itemHead, by, itemHead.token, joined);
    }
  }
  return {
    edits: joined,
    escapes,
    intent,
    joins: true,
    // The caret ends right before the inner marker, at the start of the new item's words.
    lineCaret: split + closed + newMarker.length,
    openings: { rows: [] },
    reopens,
    shiftAfter: listEnd,
    writtenWidth: newWidth,
  };
}

/** At the end of the words the new item's marker line holds none, and the caret ends at its end;
 *  where a task's words end there, the new item gets an empty box. The marks the caret stands in
 *  close there, or the split goes elsewhere (`closeMarksAtEnd`). An empty marker line splits where
 *  its words would start, before the later blocks; any other goes after its line, or after the
 *  blank lines that follow it (`newItemPlace`). The new marker line goes on a line of its own
 *  (`ownLineForm`), or, where a sublist whose first item cannot interrupt a paragraph follows
 *  there, takes that item's marker on its line (`joinedForm`). A join can still put a later block
 *  in another holder, so the branch also returns the form with the new marker on a line of its own
 *  right above the sublist, which moves as the other blocks do (`ownLine`). After a task, whose new
 *  item gets an empty box, that box would make the marker after it words, so there the new marker
 *  line, with its box and a blank line after it, goes before the sublist as before any other
 *  content: the box gives the new item content, so the item goes on past that blank line and holds
 *  the sublist, and the words typed after the box are the task's, as in the editor. So does the new
 *  marker line, without the box and its blank line, of any item where CommonMark reads no list
 *  there. */
export function splitAtEnd(text: string, context: SplitContext): SplitOutcome {
  const { blankMarkerLine, box, end, found, head, leftLine, lineEnd, words } = context;
  const marks = closeMarksAtEnd(text, context);
  if (marks.kind !== "closed") return marks;
  const { place: split, sublist } = blankMarkerLine
    ? { place: words, sublist: undefined }
    : newItemPlace(text, head, end, found.quotes, lineEnd);
  const written: EndSplit = {
    closed: marks.closed,
    edits: [...leftLine.edits, ...marks.edits],
    escapes: marks.escapes,
    reopens: marks.reopens,
    split,
  };
  const list =
    sublist === undefined || box !== undefined ? undefined : sublistAt(found.item, sublist.at);
  const listEnd = list === undefined ? undefined : blockEnd(text, list);
  if (sublist === undefined || list === undefined || listEnd === undefined) {
    return { form: ownLineForm(text, context, written), kind: "form" };
  }
  const joined = joinedForm(text, context, written, sublist, list, listEnd);
  if (joined === undefined) return undefined;
  return { form: joined, kind: "form", ownLine: ownLineForm(text, context, written) };
}
