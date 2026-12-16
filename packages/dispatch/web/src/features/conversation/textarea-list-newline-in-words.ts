import { sourceLine } from "./textarea-list-box-reading";
import {
  codeOnOneLine,
  codePlace,
  codeSpanAt,
  codeSpansPastLine,
  newItemCodeSpan,
} from "./textarea-list-code-span";
import type { SourceEdit } from "./textarea-list-edits";
import {
  afterOpeners,
  closingPlace,
  literalSplitRun,
  literalTextAt,
  loneBackslashEnds,
  relocatedClose,
  splitMarks,
} from "./textarea-list-inline";
import { contentIndent, newMarkerColumns } from "./textarea-list-marker";
import { blockSyntaxEscape, rowsOutsideTables } from "./textarea-list-newline-escapes";
import { wordsAfterLine } from "./textarea-list-newline-split";
import type { LineOpenings, SplitContext, SplitForm } from "./textarea-list-newline-split-context";
import { lineEndAt, lineStart, lineView, sourceLead } from "./textarea-list-reading";

/** The newline key's split inside an item's words, the one branch of the split that neither stands
 *  at the start of the words nor at their end (`textarea-list-newline-split.ts`). */

/** The split inside the words, where the caret stands before more than blanks on its line. The
 *  editor's caret stands before the blanks after it, at the start of the new item's words, so the
 *  blanks go after the new marker, and after a task's new box, and the caret ends before them;
 *  inside a link it ends after the link's opening bracket. GFM's flanking rules use Unicode
 *  whitespace, unlike list padding, which uses only spaces and tabs: micromark, which reads the
 *  box's text as the Proof editor does, takes it as JavaScript's `\s` (`unicodeWhitespace`,
 *  https://github.com/micromark/micromark/blob/main/packages/micromark-util-character/dev/index.js),
 *  which `trimEnd` trims too. Strong, emphasis and strikethrough close before the whitespace
 *  before the caret and reopen after the whitespace after it; a link keeps every blank there
 *  inside its brackets, the marks inside it closing before the blanks and opening after them,
 *  and a code span keeps all of it. After a task's new box all of it is words and moves nothing.
 *  After a marker, leading spaces and tabs outside a link stay where the parser reads them as
 *  wider padding, and later blocks move by that parsed column. Where those blanks would instead
 *  open code, they go; Unicode whitespace stays as words before the reopened marks. Where no
 *  whitespace comes first, the caret ends past the opening delimiters of the new item's marks
 *  (`afterOpeners`), so the words typed there take those marks, as in the editor, but before a
 *  code span's, which the editor does not extend to words typed before it. A numbered item counts
 *  on, and after a task's words, or inside them, the new item gets an empty box.
 *
 *  At the start of the words of a later line of the paragraph, the editor's caret stands after
 *  the line break, which it holds as a space of the words, and the split leaves that space at
 *  the end of the item's words. So the split stands where that line break is (`breakAt`): the
 *  new marker line takes its place, with the quotes and indent after it and the whitespace
 *  before it, and the words before it end, and their marks close, as at the end of their line
 *  (`closingPlace`), but before a run of hard breaks there, which stays, each as written
 *  (`completedBreakRun`). A link that holds the run closes after it, on the next line at the
 *  item's content column, with the marks around it, and opens again in the new item; the marks
 *  inside it close before the run, and so do all of them where no link holds it, and an empty
 *  inline link, which contributes no native content but keeps those breaks inside the old
 *  paragraph, goes after the run. No line of nothing but blanks stays in the item, which would
 *  part its paragraph. A code span keeps its blanks, its line break among them, but for one whose
 *  closing delimiter of three or more backticks would open fenced code first on the caret's line
 *  (`fences`): where that line lacks one of the item's quotes or stands less than four columns
 *  past the item's content column, as fenced code can interrupt a paragraph there. There too the
 *  split takes the place of the line break, and the code before the caret ends with the space GFM
 *  reads that line break as, then the columns of the caret's line past its containers' before the
 *  caret, which are code too (`codePlace`), right before the closing delimiter (`codeBreak`), as
 *  the editor's code ends with the line break it holds and those columns. Four or more columns
 *  past it, where no fence opens and the line goes on with the paragraph, the closing delimiter
 *  goes where the caret stands, after those columns, and the code keeps its line break.
 *
 *  Where a split cuts a run of literal emphasis or strikethrough delimiters, both halves are
 *  escaped where either can open or close a mark at its new edge: changing the run's length can
 *  make delimiters pair that GFM read as literal words before the split (`literalSplitRun`).
 *  Where neither can, as in a run of tildes between spaces, they stay the same words without
 *  escapes. Literal `][` and an exposed protocol or `www.` get a backslash for the same reason
 *  (`literalTextAt`). Where marks close before the caret, an unescaped backslash that ends their
 *  words gets a second one, so it escapes no closing delimiter (`loneBackslashEnds`).
 *
 *  A non-code mark cannot open immediately before the remaining whitespace's line break: it opens
 *  again at its next words, after each line's quotes and indent and whitespace
 *  (`wordsAfterLine`). Where nothing but blanks stands between there and the end of the mark's
 *  words, or between its start and the caret, the mark would hold nothing but blanks on one side:
 *  the newline is the browser's own, whose line break leaves no blank line in the mark. With no
 *  words of the mark before the caret but blanks at a later line's start, the editor's caret
 *  stands before the mark (`replan`).
 *
 *  Words typed at the caret take the blanks kept as the new marker's padding off the new item's
 *  content column, and each column of a later line of a code span past that column is code: a
 *  code span of the new item's words that goes on past its line goes on that line instead, its
 *  fence kept, as GFM reads its code, so GFM reads the editor's code before and after words are
 *  typed (`codeOnOneLine`). A code span split here opens again first in the new item's words
 *  where no mark opens around it; where its fence of three or more backticks would open fenced
 *  code there, as where the span closes on a later line, it opens again with a shorter fence or
 *  goes on its first line (`newItemCodeSpan`). With no mark open again and no task's new box
 *  before them, the words after the caret stand at the start of the new item's content: the blanks
 *  before them, which outside marks hold only spaces and tabs, widen the new marker's padding or
 *  go, and their opening is one the escape pass judges (`newWords`), unless a code span already
 *  goes on that line (`oneLine`), whose closing fence then opens none, or the escaped rest of a
 *  literal run already reads as words (`escapedRun`). The line the split leaves is one too
 *  (`left`), and so is each line of the paragraph's run under the new item's first line that a
 *  table GFM read before the key did not hold as a row (`rows`). Each slice read here but the
 *  words before a later line's line break lies on the split's line, so none holds a line break. */
export function splitInWords(
  text: string,
  context: SplitContext
): SplitForm | { readonly kind: "replan"; readonly at: number } | undefined {
  const {
    box,
    closers,
    completed,
    emptyBox,
    found,
    head,
    inner,
    innerClosers,
    intent,
    lead,
    leftLine,
    lineEnd,
    linkAt,
    linkClosers,
    linkOpeners,
    marks,
    newMarker,
    newWidth,
    nodes,
    openers,
    padding,
    place,
    runEnd,
    start,
    table,
    token,
    words,
    boxEnd,
  } = context;
  const edits: SourceEdit[] = [...leftLine.edits];
  const escapes: SourceEdit[] = [];
  let writtenWidth = newWidth;
  let reopens: readonly SourceEdit[] = [];
  let rows: readonly number[] = [];
  // Where the words of the line that holds `at` start: after the marker on the marker line, after
  // the quotes and indent on a later line.
  const lineWordsAt = (at: number) => {
    const from = lineStart(text, at);
    if (from === start) return words;
    return Math.min(at, sourceLine(text, from).contentStart);
  };
  let cut = place;
  let backslash = "";
  let carried: string | undefined;
  const blanks = inner?.code
    ? ""
    : ((inner === undefined ? /^[ \t]*/ : /^\s*/).exec(text.slice(place, lineEnd))?.[0] ?? "");
  const resume = place + blanks.length;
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
    // The whitespace the marks inside a link cannot close after stays before the run, outside
    // them.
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
    if (inner !== undefined && closing.cut === inner.wordsStart) {
      return { at: inner.start, kind: "replan" };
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
      ? newMarkerColumns(lead, token, `${padding}${blanks.slice(0, paddingEnd)}`)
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
  const leftFrom = lineStart(text, cut);
  const leftView = lineView(sourceLine(text, leftFrom), found.quotes);
  const lazyLeft =
    leftFrom !== start && (leftView.quotes < found.quotes || leftView.indent < contentIndent(head));
  const reopenLater = inner !== undefined && !inner.code && resume === lineEnd;
  if (reopenLater) {
    const reopen = wordsAfterLine(text, lineEnd, /^\s*/);
    if (reopen >= inner.wordsEnd) return undefined;
    // A link opens again before the blanks, which it holds, and only the marks inside it there.
    const inside = openers.slice(linkOpeners.length);
    if (inside !== "") reopens = [{ end: reopen, start: reopen, text: inside }];
  }
  const oneLine = keepsBlanks && !reopenLater ? codeSpansPastLine(text, nodes, resume) : [];
  for (const span of oneLine) escapes.push(codeOnOneLine(text, span, span.start));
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
  let lineCaret = cut + line.length + literalShift;
  // With no blank first, the words typed there take the marks the new item's words open with,
  // but the editor's code mark does not reach words typed right before the code. Where the marks
  // open on a later line (`reopenLater`), the kept whitespace holds more than spaces and tabs, so
  // it is never empty. Blanks a link holds follow its opening delimiters, before the caret.
  if (kept === "") {
    lineCaret += outerOpeners.length + afterOpeners(text, nodes, resume) - resume;
  } else {
    lineCaret += linkOpeners.length;
  }
  const newWords: LineOpenings["newWords"] =
    inner === undefined &&
    box === undefined &&
    !escapedRun &&
    !oneLine.some((span) => span.start === resume)
      ? { at: resume, marker: `${token}${padding}${kept}` }
      : undefined;
  // The run's next line goes on in the new item under its first line, the words after the split;
  // a row of a table GFM read before the key stays one.
  if (table !== undefined && runEnd > lineEnd) {
    const next = text.indexOf("\n", lineEnd) + 1;
    rows = rowsOutsideTables(text, table, next, runEnd);
  }
  return {
    edits,
    escapes,
    intent,
    lineCaret,
    openings: {
      left: { closing: leftEnd, cut, lazy: lazyLeft, words: lineWordsAt(cut) },
      newWords,
      rows,
    },
    reopens,
    writtenWidth,
  };
}
