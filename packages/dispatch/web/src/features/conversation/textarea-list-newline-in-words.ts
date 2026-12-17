import { sourceLine } from "./textarea-list-box-reading";
import { codeOnOneLine, codeSpansPastLine, newItemCodeSpan } from "./textarea-list-code-span";
import type { SourceEdit } from "./textarea-list-edits";
import {
  afterOpeners,
  type BreakRun,
  closingPlace,
  codePlace,
  codeSpanAt,
  joinedRun,
  literalSplitRun,
  literalTextAt,
  loneBackslashEnds,
  type Mark,
  markAtEdge,
  relocatedClose,
  splitMarks,
} from "./textarea-list-inline";
import { contentIndent, newMarkerColumns } from "./textarea-list-marker";
import { blockSyntaxEscape, rowsOutsideTables } from "./textarea-list-newline-escapes";
import {
  type LineOpenings,
  type SplitContext,
  type SplitOutcome,
  wordsAfterLine,
} from "./textarea-list-newline-split-context";
import { lineEndAt, lineStart, lineView, sourceLead } from "./textarea-list-reading";

/** The newline key's split inside an item's words, the one branch of the split that neither stands
 *  at the start of the words nor at their end. */

/** `delimiters` with each `*` written `_` and each `_` written `*`. */
function otherDelimiter(delimiters: string): string {
  return delimiters.replace(/[*_]/g, (char) => (char === "*" ? "_" : "*"));
}

/** The starts of the marks among `marks`, outermost first, that a split inside them writes with the
 *  other delimiter, `_` for `*` and `*` for `_` (`otherDelimiter`): emphasis or strong right inside
 *  a mark of the same character. The key writes the two marks' delimiters side by side at the
 *  split, closing in the split item and opening again in the new one, and where the person's
 *  delimiters of the two stand side by side on the other edge of that item, as `**` that opens
 *  emphasis in emphasis, GFM would read both runs as another mark, as `**x**` is strong. So the
 *  inner mark takes the other character in that item, both its delimiters: in the split item
 *  (`left`) where it opens right after the outer mark opens, in the new item (`right`) where it
 *  closes right before the outer mark closes. GFM then reads both marks on each side. */
function respelledMarks(marks: readonly Mark[]) {
  const left = new Set<number>();
  const right = new Set<number>();
  for (const [index, inner] of marks.entries()) {
    const outer = marks[index - 1];
    const char = inner.open[0] ?? "";
    if (outer === undefined || !outer.flanking || !inner.flanking || !/[*_]/.test(char)) continue;
    if (outer.open.at(-1) !== char) continue;
    if (inner.start === outer.wordsStart) left.add(inner.start);
    if (inner.end === outer.wordsEnd) right.add(inner.start);
  }
  return { left, right };
}

/** `context` with the delimiters the split writes for the marks it respells (`respelledMarks`):
 *  their closing ones, in the split item, where `left` holds their starts, and their opening ones,
 *  in the new item, where `right` does. */
function respelledContext(
  context: SplitContext,
  left: ReadonlySet<number>,
  right: ReadonlySet<number>
): SplitContext {
  if (left.size === 0 && right.size === 0) return context;
  const { linkAt, marks } = context;
  const closing = context.closing.map((each, index) =>
    left.has(marks[marks.length - 1 - index]?.start ?? -1) ? otherDelimiter(each) : each
  );
  const opening = marks.map((mark) =>
    right.has(mark.start) ? otherDelimiter(mark.open) : mark.open
  );
  const closers = closing.join("");
  const innerClosers = closing.slice(0, marks.length - 1 - linkAt).join("");
  return {
    ...context,
    closers,
    closing,
    innerClosers,
    linkClosers: closers.slice(innerClosers.length),
    linkOpeners: opening.slice(0, linkAt + 1).join(""),
    openers: opening.join(""),
  };
}

/** Where the split inside the words stands on its line: the blanks right after the caret, which go
 *  after the new marker (`blanks`), where the words after them start (`resume`), and, at the start
 *  of the words of a later line of the paragraph, where the line break before them stands
 *  (`breakAt`). */
interface InWordsPlace {
  readonly blanks: string;
  readonly resume: number;
  readonly breakAt: number | undefined;
}

/** Where the split inside the words stands on its line (`InWordsPlace`). GFM's flanking rules use
 *  Unicode whitespace, unlike list padding, which uses only spaces and tabs: micromark, which reads
 *  the box's text as the Proof editor does, takes it as JavaScript's `\s` (`unicodeWhitespace`,
 *  https://github.com/micromark/micromark/blob/main/packages/micromark-util-character/dev/index.js),
 *  so inside a mark every such blank after the caret moves, outside marks only spaces and tabs,
 *  and in a code span none. At the start of the words of a later line of the paragraph, the
 *  editor's caret stands after the line break, which it holds as a space of the words, so the split
 *  stands where that line break is. A code span keeps its blanks, its line break among them, but
 *  for one whose closing delimiter of three or more backticks would open fenced code first on the
 *  caret's line (`fences`): where that line lacks one of the item's quotes or stands less than four
 *  columns past the item's content column, as fenced code can interrupt a paragraph there. There
 *  too the split takes the place of the line break. */
function inWordsPlace(text: string, context: SplitContext): InWordsPlace {
  const { found, head, inner, lineEnd, place, start } = context;
  const blanks = inner?.code
    ? ""
    : ((inner === undefined ? /^[ \t]*/ : /^\s*/).exec(text.slice(place, lineEnd))?.[0] ?? "");
  const lineFrom = lineStart(text, place);
  const source = sourceLine(text, lineFrom);
  const lineIndent = lineView(source, found.quotes, head.definitions);
  const codeBlanks = inner?.code ? source.codeBlanks : undefined;
  const fences =
    /`{3}/.test(inner?.close ?? "") &&
    (lineIndent.quotes < found.quotes ||
      lineIndent.definitions < head.definitions ||
      lineIndent.indent + (codeBlanks?.columnsAt(place) ?? 0) < contentIndent(head) + 4);
  const breakAt =
    lineFrom > start &&
    (!inner?.code || fences) &&
    place >= source.contentStart &&
    place <= (codeBlanks?.end ?? source.contentStart)
      ? lineEndAt(text, lineFrom - 1)
      : undefined;
  return { blanks, breakAt, resume: place + blanks.length };
}

/** Where the words the split leaves in the split item end (`cut`), the backslash that keeps one
 *  that ends them from escaping the closing delimiters after it (`backslash`), what the split item's
 *  line ends with where a run of hard breaks stays in it (`carried`), and the code a code span's
 *  split puts before its closing delimiter where the split takes the place of a line break inside
 *  it (`codeBreak`). */
interface WordsCut {
  readonly kind: "cut";
  readonly cut: number;
  readonly backslash: string;
  readonly carried: string | undefined;
  readonly codeBreak: string;
}

/** The cut of a split whose caret stands after a run of hard breaks the split item keeps
 *  (`completed`, `completedBreakRun`), as at the end of the line that a hard break ends: the words
 *  before the run end, and their marks close, as at the end of their line (`closingPlace`), but
 *  before the run, which stays, each break as written. A link that holds the run closes after it,
 *  on the next line at the item's content column, with the marks around it, and opens again in the
 *  new item; the marks inside it close before the run, and so do all of them where no link holds
 *  it, and an empty inline link, which contributes no native content but keeps those breaks inside
 *  the old paragraph, goes after the run. A literal run that the words end with, which the closing
 *  delimiter right after it would join, is escaped (`joinedRun`), and the marks whose starts
 *  `respelled` holds close with the other delimiter (`respelledMarks`). */
function breakRunCut(
  text: string,
  context: SplitContext,
  completed: BreakRun,
  respelled: ReadonlySet<number>
): WordsCut {
  const { head, marks, nodes, words } = context;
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
  const wordsEnd = closing?.cut ?? from;
  const close = (each: typeof marks) =>
    each
      .map((mark) => {
        const written = relocatedClose(text, mark.wordsEnd, mark.end);
        return respelled.has(mark.start) ? otherDelimiter(written) : written;
      })
      .reverse()
      .join("");
  const closers = close(before);
  const joined = joinedRun(text, nodes, wordsEnd, closers[0] ?? "", true);
  const cut = joined?.[0] ?? wordsEnd;
  const escaped = text.slice(cut, wordsEnd).replace(/[*_~]/g, "\\$&");
  const prefix = sourceLead(sourceLine(text, head.at), words);
  const breaks = completed.spellings.map((spelling) => `${spelling}\n${prefix}`).join("");
  const after = link === undefined ? "[]()" : close(marks.slice(0, marks.indexOf(link) + 1));
  const backslash = closing?.backslash ?? "";
  const carried = `${escaped}${backslash}${closers}${text.slice(wordsEnd, from)}${breaks}${after}`;
  return { backslash: "", carried, codeBreak: "", cut, kind: "cut" };
}

/** Where the split inside the words cuts them (`WordsCut`), with the caret's line break at
 *  `breakAt` where it stands at the start of a later line's words (`inWordsPlace`): after a run of
 *  hard breaks the split item keeps (`breakRunCut`); in a code span, at that line break, with the
 *  code before the caret ending with the space GFM reads that line break as, then the columns of
 *  the caret's line past its containers' before the caret, which are code too (`codePlace`), as the
 *  editor's code ends with the line break it holds and those columns; elsewhere at that line break,
 *  the words before it ending, and their marks closing, as at the end of their line
 *  (`closingPlace`); inside a mark, before the whitespace before the caret, a link keeping every
 *  blank there; and anywhere else at the caret. Where marks close before the caret, an unescaped
 *  backslash that ends their words gets a second one, so it escapes no closing delimiter
 *  (`loneBackslashEnds`). With no words of the mark before the caret but blanks at a later line's
 *  start, the editor's caret stands before the mark (`replan`). Undefined where the code span the
 *  caret stands in has no place in the words. */
function wordsCut(
  text: string,
  context: SplitContext,
  breakAt: number | undefined,
  left: ReadonlySet<number>
): WordsCut | { readonly kind: "replan"; readonly at: number } | undefined {
  const { boxEnd, completed, inner, nodes, place } = context;
  if (completed !== undefined) return breakRunCut(text, context, completed, left);
  if (breakAt !== undefined && inner?.code) {
    const span = codeSpanAt(text, nodes, inner.start);
    if (span === undefined) return undefined;
    const code = codePlace(text, span, place);
    const codeBreak = ` ${(code.lines[code.line] ?? "").slice(0, code.at)}`;
    return { backslash: "", carried: undefined, codeBreak, cut: breakAt, kind: "cut" };
  }
  if (breakAt !== undefined) {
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
    const backslash = inner === undefined ? "" : closing.backslash;
    return { backslash, carried: undefined, codeBreak: "", cut: closing.cut, kind: "cut" };
  }
  if (inner !== undefined && !inner.code) {
    const before = text.slice(inner.wordsStart, place);
    // A link keeps every blank before the caret inside its brackets.
    const cut = inner.wordsStart + (inner.flanking ? before.trimEnd() : before).length;
    const backslash = loneBackslashEnds(text, nodes, inner.wordsStart, cut) ? "\\" : "";
    return { backslash, carried: undefined, codeBreak: "", cut, kind: "cut" };
  }
  return { backslash: "", carried: undefined, codeBreak: "", cut: place, kind: "cut" };
}

/** The escapes of the literal words at the split inside the words: the literal run of emphasis or
 *  strikethrough delimiters the split cuts, outside code and where neither a run of hard breaks nor
 *  a later line's line break (`breakAt`) stands at the caret (`literal`, `literalSplitRun`), where
 *  the words the split leaves end at its start, with whether the new item's words open with its
 *  escaped rest (`escapedRun`), or, there too, the literal run the words the split leaves end with
 *  at `cut`, which the closing delimiter the key writes right after it would join (`joinedRun`); a
 *  backslash before a literal `]` right before the caret, where `[` follows it and no backslash
 *  escapes it already (`bracket`); and, in `escapes`, that escaped rest, the literal run the new
 *  item's words open with at `resume`, which the delimiter opened again right before it would
 *  join, and a backslash before the colon of an `http:` or `https:` address, or the dot of `www.`,
 *  that the new item's words open with at `resume` (`literalTextAt`); and where those words open
 *  with punctuation, an escape or a backslash among them, right after the innermost mark opened
 *  again and punctuation before it, the literal rest of the run that holds that mark's closing
 *  delimiter. Changing the run's length can make delimiters pair that GFM read as literal words
 *  before the split, and the split can expose `][` or an address that GFM would read otherwise. */
function literalEscapes(
  text: string,
  context: SplitContext,
  breakAt: number | undefined,
  resume: number,
  cut: number
): {
  readonly literal: readonly [number, number] | undefined;
  readonly escapedRun: boolean;
  readonly bracket: SourceEdit | undefined;
  readonly escapes: readonly SourceEdit[];
} {
  const { closers, completed, inner, lineEnd, nodes, openers, place } = context;
  const escapes: SourceEdit[] = [];
  const literal =
    completed === undefined && breakAt === undefined && !inner?.code
      ? (literalSplitRun(text, nodes, place) ?? joinedRun(text, nodes, cut, closers[0] ?? "", true))
      : undefined;
  // Where the split stands inside the run, the new item's words open with its escaped rest.
  const escapedRun = literal !== undefined && place < literal[1];
  if (literal !== undefined && escapedRun) {
    escapes.push({
      end: literal[1],
      start: place,
      text: text.slice(place, literal[1]).replace(/[*_~]/g, "\\$&"),
    });
  }
  const opened = escapedRun
    ? undefined
    : joinedRun(text, nodes, resume, openers.at(-1) ?? "", false);
  if (opened !== undefined) {
    const [start, end] = opened;
    escapes.push({ end, start, text: text.slice(start, end).replace(/[*_~]/g, "\\$&") });
  }
  // Between punctuation the delimiter opened again can close too, and then a closing run longer
  // than the mark's own closing delimiter closes nothing (CommonMark's rule of 3).
  const between =
    (escapedRun || opened !== undefined || /[\p{P}\p{S}]/u.test(text[resume] ?? "")) &&
    inner?.flanking === true &&
    /[\p{P}\p{S}]/u.test(openers.at(-2) ?? "");
  const rest =
    between && inner !== undefined
      ? joinedRun(text, nodes, inner.end, inner.close.at(-1) ?? "", false)
      : undefined;
  if (rest !== undefined) {
    const [start, end] = rest;
    escapes.push({ end, start, text: text.slice(start, end).replace(/[*_~]/g, "\\$&") });
  }
  const bracketWords =
    text[place - 1] === "]" && text[place] === "[" ? literalTextAt(nodes, place - 1) : undefined;
  let bracketEscapes = 0;
  while (text[place - 2 - bracketEscapes] === "\\") bracketEscapes++;
  const bracket =
    bracketWords !== undefined && bracketEscapes % 2 === 0
      ? { end: place - 1, start: place - 1, text: "\\" }
      : undefined;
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
  return { bracket, escapedRun, escapes, literal };
}

/** The blanks after the caret that the new item keeps (`kept`), out of `blanks` (`inWordsPlace`),
 *  the content column it is written with (`writtenWidth`), and how many characters of the new
 *  marker's padding the caret stands before (`inPadding`). After a task's new box all of them are
 *  words and move nothing, and a link keeps every blank there inside its brackets. After a marker,
 *  leading spaces and tabs outside a link stay where the parser reads them as wider padding
 *  (`keepsBlanks`), and later blocks move by that parsed column. Where they would instead open
 *  code, one space of them stays as that padding, so a word typed at the caret before it stays
 *  apart from the words after it, as the editor keeps those blanks in its words; the others go,
 *  and Unicode whitespace stays as words before the reopened marks. Where even one space would
 *  open code, past a marker padded to four columns, they all go, and the caret stands after the
 *  padding's first space instead, so the rest of the padding keeps the typed word apart. */
function keptBlanks(
  context: SplitContext,
  blanks: string
): {
  readonly kept: string;
  readonly keepsBlanks: boolean;
  readonly writtenWidth: number;
  readonly inPadding: number;
} {
  const { box, lead, linkAt, newWidth, padding, token } = context;
  if (box !== undefined || linkAt !== -1) {
    return { inPadding: 0, keepsBlanks: false, kept: blanks, writtenWidth: newWidth };
  }
  const paddingEnd = /^[ \t]*/.exec(blanks)?.[0].length ?? 0;
  const kept = blanks.slice(paddingEnd);
  if (paddingEnd === 0) return { inPadding: 0, keepsBlanks: false, kept, writtenWidth: newWidth };
  for (const spaces of [blanks.slice(0, paddingEnd), " "]) {
    const padded = newMarkerColumns(lead, token, `${padding}${spaces}`);
    if (padded.width > newWidth) {
      return {
        inPadding: 0,
        keepsBlanks: true,
        kept: `${spaces}${kept}`,
        writtenWidth: padded.width,
      };
    }
  }
  return { inPadding: padding.length - 1, keepsBlanks: false, kept, writtenWidth: newWidth };
}

/** What the split item's line ends with after the words the split leaves, which end at `cut`
 *  (`wordsCut`): the backslash that keeps a backslash before them words, a code span's code before
 *  its closing delimiter, and the marks' closing delimiters, around the blanks before the caret
 *  that a link keeps inside its brackets, the marks inside it closing before them; where the split
 *  cuts a literal run of delimiters (`literal`), the part the item keeps, escaped, before all the
 *  closing delimiters; or the run of hard breaks the item keeps and what closes after it
 *  (`carried`). At the start of a later line the split takes the place of its line break at
 *  `breakAt`, and of the spaces and tabs CommonMark drops around it. Any other blanks before it
 *  stay: a link holds them, and a flanking mark, which closes before Unicode whitespace, leaves
 *  them after its closing delimiters. */
function leftLineEnd(
  text: string,
  context: SplitContext,
  words: WordsCut,
  cut: number,
  breakAt: number | undefined,
  literal: readonly [number, number] | undefined
): string {
  const { innerClosers, linkClosers, place } = context;
  const { backslash, carried, codeBreak } = words;
  if (carried !== undefined) return carried;
  const before =
    breakAt === undefined
      ? text.slice(cut, place)
      : text.slice(cut, breakAt).replace(/[ \t]+$/, "");
  if (literal === undefined)
    return `${backslash}${codeBreak}${innerClosers}${before}${linkClosers}`;
  // The blanks between the escaped run and the caret stay after the marks that close before them.
  const escapedEnd = Math.min(literal[1], place);
  const escaped = text.slice(cut, escapedEnd).replace(/[*_~]/g, "\\$&");
  return `${backslash}${codeBreak}${escaped}${innerClosers}${text.slice(escapedEnd, place)}${linkClosers}`;
}

/** The line the split leaves before the new marker line, for the escape pass (`LineOpenings`):
 *  where its words start, after the marker on the marker line and after the quotes and indent on a
 *  later line, where they end (`cut`), what the key writes after them there (`closing`), and
 *  whether it is a lazy line, short of the item's quotes or content column. */
function leftOpening(
  text: string,
  context: SplitContext,
  cut: number,
  closing: string
): NonNullable<LineOpenings["left"]> {
  const { found, head, start, words } = context;
  const from = lineStart(text, cut);
  const source = sourceLine(text, from);
  const view = lineView(source, found.quotes, head.definitions);
  return {
    closing,
    cut,
    lazy:
      from !== start &&
      (view.quotes < found.quotes ||
        view.definitions < head.definitions ||
        view.indent < contentIndent(head)),
    words: from === start ? words : Math.min(cut, source.contentStart),
  };
}

/** How the code span the split stands in opens again first in the new item's words, at `resume`,
 *  where no mark opens around it, `outerOpeners` being the marks that open before it, and no task's
 *  new box goes before it: where its fence of three or more backticks would open fenced code there,
 *  as where the span closes on a later line, with a shorter fence or on its first line
 *  (`newItemCodeSpan`), with the edits that writes it so; anywhere else with its own opening
 *  delimiter; none outside code. */
function reopenedCode(
  text: string,
  context: SplitContext,
  resume: number,
  outerOpeners: string
): { readonly open: string; readonly edits: readonly SourceEdit[] } {
  const { box, inner, lineEnd, nodes, padding, token } = context;
  const open = inner?.code ? inner.open : "";
  if (!inner?.code || outerOpeners !== "" || box !== undefined) return { edits: [], open };
  const opens = `${inner.open}${text.slice(resume, lineEnd)}`;
  const span =
    blockSyntaxEscape(opens, `${token}${padding}`) === undefined
      ? undefined
      : codeSpanAt(text, nodes, inner.start);
  if (span === undefined) return { edits: [], open };
  const written = newItemCodeSpan(text, span, resume);
  return {
    edits: written.edits,
    open: `${written.fence}${inner.open.slice(span.run).replace(/\r\n?|\n/g, " ")}`,
  };
}

/** The split inside the words, where the caret stands before more than blanks on its line
 *  (`inWordsPlace`). The editor's caret stands before the blanks after it, at the start of the new
 *  item's words, so the blanks go after the new marker, and after a task's new box, and the caret
 *  ends before them (`keptBlanks`); inside a link it ends after the link's opening bracket.
 *  Strong, emphasis and strikethrough close before the whitespace before the caret and reopen
 *  after the whitespace after it; a link keeps every blank there inside its brackets, the marks
 *  inside it closing before the blanks and opening after them, and a code span keeps all of it
 *  (`wordsCut`, `leftLineEnd`). Where no whitespace comes first, the caret ends past the opening
 *  delimiters of the new item's marks (`afterOpeners`), so the words typed there take those marks,
 *  as in the editor, but before a code span's, which the editor does not extend to words typed
 *  before it. A numbered item counts on, and after a task's words, or inside them, the new item
 *  gets an empty box. No line of nothing but blanks stays in the item, which would part its
 *  paragraph. The literal words at the cut keep their reading (`literalEscapes`).
 *
 *  A non-code mark cannot open immediately before the remaining whitespace's line break: it opens
 *  again at its next words, after each line's quotes and indent and whitespace
 *  (`wordsAfterLine`), a link before them, which it holds, and only the marks inside it there.
 *
 *  Words typed at the caret take the blanks kept as the new marker's padding off the new item's
 *  content column, or the rest of that padding where the caret stands inside it (`inPadding`),
 *  and each column of a later line of a code span past that column is code: a code span of the
 *  new item's words that goes on past its line goes on that line instead, its fence kept, as GFM
 *  reads its code, so GFM reads the editor's code before and after words are typed
 *  (`codeOnOneLine`). A code span split here opens again first in the new item's words where no
 *  mark opens around it (`reopenedCode`). With no mark open again and no task's new box
 *  before them, the words after the caret stand at the start of the new item's content: the blanks
 *  before them, which outside marks hold only spaces and tabs, widen the new marker's padding or
 *  go, and their opening is one the escape pass judges (`newWords`), unless a code span already
 *  goes on that line (`oneLine`), whose closing fence then opens none, or the escaped rest of a
 *  literal run already reads as words (`escapedRun`). The line the split leaves is one too
 *  (`left`, `leftOpening`), and so is each line of the paragraph's run under the new item's first
 *  line that a table GFM read before the key did not hold as a row (`rows`). Each slice read here
 *  but the words before a later line's line break lies on the split's line, so none holds a line
 *  break. */
export function splitInWords(text: string, context: SplitContext): SplitOutcome {
  const { left, right } = respelledMarks(context.marks);
  const spelled = respelledContext(context, left, right);
  const { box, emptyBox, inner, intent, leftLine, lineEnd, linkOpeners, newMarker } = spelled;
  const { nodes, openers, padding, runEnd, table, token } = spelled;
  const { blanks, breakAt, resume } = inWordsPlace(text, spelled);
  const leftWords = wordsCut(text, spelled, breakAt, left);
  if (leftWords?.kind !== "cut") return leftWords;
  const { bracket, escapedRun, escapes, literal } = literalEscapes(
    text,
    spelled,
    breakAt,
    resume,
    leftWords.cut
  );
  const cut = literal === undefined ? leftWords.cut : literal[0];
  // The person's own delimiters of a respelled mark: its opening one in the split item, its
  // closing one in the new item.
  const respelt = (from: number, to: number) => ({
    end: to,
    start: from,
    text: otherDelimiter(text.slice(from, to)),
  });
  // A mark of the same character as the innermost one the split closes, closed right at the cut
  // after opening right where that one's words open, or opened right where the new item's words
  // open and closing right where that one's words close, stands with all its delimiters beside the
  // ones the key writes, so it takes the other character too.
  const closed = inner?.flanking ? markAtEdge(text, nodes, cut, true) : undefined;
  const reopened_ = inner?.flanking ? markAtEdge(text, nodes, resume, false) : undefined;
  const edgeLeft =
    closed !== undefined &&
    inner !== undefined &&
    closed.close.at(-1) === spelled.closers[0] &&
    closed.start === inner.wordsStart
      ? [closed]
      : [];
  const edgeRight =
    reopened_ !== undefined &&
    inner !== undefined &&
    reopened_.open[0] === openers.at(-1) &&
    reopened_.end === inner.wordsEnd
      ? [reopened_]
      : [];
  const opening = [
    ...context.marks
      .filter((mark) => left.has(mark.start))
      .map((m) => respelt(m.start, m.wordsStart)),
    ...edgeLeft.flatMap((m) => [respelt(m.start, m.wordsStart), respelt(m.wordsEnd, m.end)]),
  ];
  const closing = [
    ...context.marks.filter((mark) => right.has(mark.start)).map((m) => respelt(m.wordsEnd, m.end)),
    ...edgeRight.flatMap((m) => [respelt(m.start, m.wordsStart), respelt(m.wordsEnd, m.end)]),
  ];
  const { inPadding, kept, keepsBlanks, writtenWidth } = keptBlanks(spelled, blanks);
  const leftEnd = leftLineEnd(text, spelled, leftWords, cut, breakAt, literal);
  const line = `${leftEnd}${newMarker}${emptyBox}`;
  const reopenLater = inner !== undefined && !inner.code && resume === lineEnd;
  const inside = openers.slice(linkOpeners.length);
  const reopen = reopenLater && inside !== "" ? wordsAfterLine(text, lineEnd, /^\s*/) : undefined;
  const oneLine =
    (keepsBlanks || inPadding > 0) && !reopenLater ? codeSpansPastLine(text, nodes, resume) : [];
  const outerOpeners = openers.slice(0, openers.length - (inner?.code ? inner.open.length : 0));
  const code = reopenedCode(text, spelled, resume, outerOpeners);
  const reopened = `${outerOpeners}${code.open}`;
  const resumed = `${linkOpeners}${kept}${reopenLater ? "" : reopened.slice(linkOpeners.length)}`;
  const shift = bracket === undefined ? 0 : bracket.text.length;
  // With no blank first, the words typed there take the marks the new item's words open with,
  // but the editor's code mark does not reach words typed right before the code. Where the marks
  // open on a later line (`reopenLater`), the kept whitespace holds more than spaces and tabs, so
  // it is never empty. Blanks a link holds follow its opening delimiters, before the caret, and a
  // caret inside the padding stands before every opener.
  const opened =
    kept === "" && inPadding === 0
      ? outerOpeners.length + afterOpeners(text, nodes, resume) - resume
      : linkOpeners.length - inPadding;
  const newWords: LineOpenings["newWords"] =
    inner === undefined &&
    box === undefined &&
    !escapedRun &&
    !oneLine.some((span) => span.start === resume)
      ? { at: resume, marker: `${token}${padding}${kept}` }
      : undefined;
  // The run's next line goes on in the new item under its first line, the words after the split;
  // a row of a table GFM read before the key stays one.
  const rows =
    table !== undefined && runEnd > lineEnd
      ? rowsOutsideTables(text, table, text.indexOf("\n", lineEnd) + 1, runEnd)
      : [];
  return {
    form: {
      edits: [
        ...leftLine.edits,
        ...opening,
        ...(bracket === undefined ? [] : [bracket]),
        { end: resume, start: cut, text: `${line}${resumed}` },
      ].sort((a, b) => a.start - b.start),
      escapes: [
        ...escapes,
        ...closing,
        ...oneLine.map((span) => codeOnOneLine(text, span, span.start)),
        ...code.edits,
      ],
      intent,
      lineCaret: cut + line.length + shift + opened,
      openings: {
        left: leftOpening(text, spelled, cut, leftEnd),
        newWords,
        rows,
      },
      reopens: reopen === undefined ? [] : [{ end: reopen, start: reopen, text: inside }],
      writtenWidth,
    },
    kind: "form",
  };
}
