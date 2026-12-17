import { sourceLine } from "./textarea-list-box-reading";
import { codeOnOneLine, codeSpansPastLine, newItemCodeSpan } from "./textarea-list-code-span";
import type { SourceEdit } from "./textarea-list-edits";
import {
  afterOpeners,
  type BreakRun,
  closingPlace,
  codePlace,
  codeSpanAt,
  literalTextAt,
  loneBackslashEnds,
  type Mark,
  splitMarks,
} from "./textarea-list-inline";
import { contentIndent, newMarkerColumns } from "./textarea-list-marker";
import { blockSyntaxEscape, rowsOutsideTables } from "./textarea-list-newline-escapes";
import type { MarkSplit } from "./textarea-list-newline-mark-split";
import {
  cutDelimiters,
  type LineOpenings,
  lengthened,
  type SplitContext,
  type SplitOutcome,
  splitDelimiters,
  wordsAfterLine,
} from "./textarea-list-newline-split-context";
import {
  type Block,
  type Inline,
  lineEndAt,
  lineStart,
  lineView,
  sourceLead,
} from "./textarea-list-reading";

/** The newline key's split inside an item's words, the one branch of the split that neither stands
 *  at the start of the words nor at their end. */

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
  const code = inner?.kind === "code";
  const blanks = code
    ? ""
    : ((inner === undefined ? /^[ \t]*/ : /^\s*/).exec(text.slice(place, lineEnd))?.[0] ?? "");
  const lineFrom = lineStart(text, place);
  const source = sourceLine(text, lineFrom);
  const lineIndent = lineView(source, found.quotes, head.definitions);
  const codeBlanks = code ? source.codeBlanks : undefined;
  const fences =
    /`{3}/.test(inner?.close ?? "") &&
    (lineIndent.quotes < found.quotes ||
      lineIndent.definitions < head.definitions ||
      lineIndent.indent + (codeBlanks?.columnsAt(place) ?? 0) < contentIndent(head) + 4);
  const breakAt =
    lineFrom > start &&
    (!code || fences) &&
    place >= source.contentStart &&
    place <= (codeBlanks?.end ?? source.contentStart)
      ? lineEndAt(text, lineFrom - 1)
      : undefined;
  return { blanks, breakAt, resume: place + blanks.length };
}

/** A run of hard breaks the split item keeps after its words (`breakRunCut`): the backslash that
 *  keeps one that ends those words from escaping the closing delimiters after it (`backslash`), the
 *  marks that close before the run (`closed`), the blanks and breaks after them as written, each
 *  break with its line break and the item's lead on the next line (`between`), and the marks that
 *  close after the run, outermost first, a link that holds it the last of them (`after`), or none,
 *  where an empty inline link goes there instead. */
interface CarriedRun {
  readonly backslash: string;
  readonly closed: readonly Mark[];
  readonly between: string;
  readonly after: readonly Mark[] | undefined;
}

/** Where the words the split leaves in the split item end (`cut`), the backslash that keeps one
 *  that ends them from escaping the closing delimiters after it (`backslash`), the run of hard
 *  breaks the split item's line ends with where one stays in it (`carried`), and the code a code
 *  span's split puts before its closing delimiter where the split takes the place of a line break
 *  inside it (`codeBreak`). */
interface WordsCut {
  readonly cut: number;
  readonly backslash: string;
  readonly carried: CarriedRun | undefined;
  readonly codeBreak: string;
}

/** The cut of a split whose caret stands after a run of hard breaks the split item keeps
 *  (`completed`, `completedBreakRun`), as at the end of the line that a hard break ends: the words
 *  before the run end, and their marks close, as at the end of their line (`closingPlace`), but
 *  before the run, which stays, each break as written. A link that holds the run closes after it,
 *  on the next line at the item's content column, with the marks around it, and opens again in the
 *  new item; the marks inside it close before the run, and so do all of them where no link holds
 *  it, and an empty inline link, which contributes no native content but keeps those breaks inside
 *  the old paragraph, goes after the run (`CarriedRun`). */
function breakRunCut(text: string, context: SplitContext, completed: BreakRun): WordsCut {
  const { head, marks, nodes, words } = context;
  // The whitespace the marks inside a link cannot close after stays before the run, outside
  // them.
  const run = completed.start;
  const left = splitMarks(text, nodes, run);
  const link = marks.find((mark) => mark.kind === "link" && mark.wordsStart <= run);
  const linkAt = link === undefined ? -1 : left.marks.findIndex((m) => m.start === link.start);
  // A link whose words the run opens holds it, though the run's start stands before the link.
  const opened = link !== undefined && linkAt === -1;
  const closed = link === undefined ? left.marks : opened ? [] : left.marks.slice(linkAt + 1);
  const from = opened ? run : left.place;
  const last = closed.at(-1);
  const closing =
    last === undefined
      ? undefined
      : closingPlace(text, nodes, last.wordsStart, from, last.delimiter !== undefined);
  const cut = closing?.cut ?? from;
  const prefix = sourceLead(sourceLine(text, head.at), words);
  const breaks = completed.spellings.map((spelling) => `${spelling}\n${prefix}`).join("");
  return {
    backslash: "",
    carried: {
      after: link === undefined ? undefined : marks.slice(0, marks.indexOf(link) + 1),
      backslash: closing?.backslash ?? "",
      between: `${text.slice(cut, from)}${breaks}`,
      closed,
    },
    codeBreak: "",
    cut,
  };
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
 *  (`loneBackslashEnds`). With no words of a link before the caret but blanks at a later line's
 *  start, the editor's caret stands after the line break, which it holds as a space of the link's
 *  words: the split item keeps the link with those blanks and the line break, and it closes on
 *  the next line, as after a run of hard breaks the item keeps (`CarriedRun`), and the new item
 *  opens the link again. Only a link holds such words, which a flanking mark cannot open before.
 *  Undefined where the code span the caret stands in has no place in the words. */
function wordsCut(
  text: string,
  context: SplitContext,
  breakAt: number | undefined
): WordsCut | undefined {
  const { boxEnd, completed, head, inner, marks, nodes, place, words: start } = context;
  if (completed !== undefined) return breakRunCut(text, context, completed);
  const words = { backslash: "", carried: undefined } as const;
  if (breakAt !== undefined && inner?.kind === "code") {
    const span = codeSpanAt(text, nodes, inner.start);
    if (span === undefined) return undefined;
    const code = codePlace(text, span, place);
    return {
      ...words,
      codeBreak: ` ${(code.lines[code.line] ?? "").slice(0, code.at)}`,
      cut: breakAt,
    };
  }
  if (breakAt !== undefined) {
    const closing = closingPlace(
      text,
      nodes,
      inner?.wordsStart ?? boxEnd,
      breakAt,
      inner?.delimiter !== undefined
    );
    if (inner !== undefined && closing.cut === inner.wordsStart) {
      const prefix = sourceLead(sourceLine(text, head.at), start);
      return {
        ...words,
        carried: {
          after: marks,
          backslash: "",
          between: `${text.slice(inner.wordsStart, breakAt)}\n${prefix}`,
          closed: [],
        },
        codeBreak: "",
        cut: inner.wordsStart,
      };
    }
    const backslash = inner === undefined ? "" : closing.backslash;
    return { ...words, backslash, codeBreak: "", cut: closing.cut };
  }
  if (inner !== undefined && inner.kind !== "code") {
    const before = text.slice(inner.wordsStart, place);
    // A link keeps every blank before the caret inside its brackets.
    const flanking = inner.delimiter !== undefined;
    const cut = inner.wordsStart + (flanking ? before.trimEnd() : before).length;
    const backslash = loneBackslashEnds(text, nodes, inner.wordsStart, cut) ? "\\" : "";
    return { ...words, backslash, codeBreak: "", cut };
  }
  return { ...words, codeBreak: "", cut: place };
}

/** The escapes of the literal words at the split inside the words that are no delimiter runs,
 *  whose bytes `markSplit` decides: a backslash before a literal `]` right before the caret, where
 *  `[` follows it and no backslash escapes it already, where it ends a label a definition of the
 *  text names, which the split item's words would read as a shortcut reference without it
 *  (`bracket`, `shortcutBefore`); and, in `escapes`, a backslash before the colon of an `http:` or
 *  `https:` address, or the dot of `www.`, that the new item's words open with at `resume`
 *  (`literalTextAt`). The split can expose `][` or an address that GFM would read otherwise. */
function textEscapes(
  text: string,
  context: SplitContext,
  resume: number
): { readonly bracket: SourceEdit | undefined; readonly escapes: readonly SourceEdit[] } {
  const { lineEnd, nodes, place, tree } = context;
  const escapes: SourceEdit[] = [];
  const bracketWords =
    text[place - 1] === "]" && text[place] === "[" ? literalTextAt(nodes, place - 1) : undefined;
  let bracketEscapes = 0;
  while (text[place - 2 - bracketEscapes] === "\\") bracketEscapes++;
  const bracket =
    bracketWords !== undefined &&
    bracketEscapes % 2 === 0 &&
    shortcutBefore(text, nodes, tree, place)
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
  return { bracket, escapes };
}

/** The most characters GFM reads inside a link label's brackets. */
const LABEL_MAX = 999;

/** The labels the link reference definitions among `blocks`, or inside the blocks that hold
 *  blocks, name, as GFM matches a label to them (`labelIdentifier`). */
function definedLabels(blocks: readonly Block[]): Set<string> {
  const labels = new Set<string>();
  const visit = (level: readonly Block[]) => {
    for (const block of level) {
      if (block.type === "definition") labels.add(block.identifier);
      else if (block.type !== "paragraph" && "children" in block) {
        visit(block.children as readonly Block[]);
      }
    }
  };
  visit(blocks);
  return labels;
}

/** `label`, a link label's characters, as GFM matches it to a definition's (`definition`'s
 *  `identifier`): each run of blanks one space, none at its ends, case-folded. */
function labelIdentifier(label: string): string {
  return label
    .replace(/[\t\n\r ]+/g, " ")
    .replace(/^ | $/g, "")
    .toLowerCase()
    .toUpperCase()
    .toLowerCase();
}

/** Whether the literal `]` right before `place`, among the words `nodes` of `text` that `[`
 *  follows, ends a label that a link reference definition of the text names, as the box's reading
 *  of the whole text (`tree`) holds them: the `[` after it kept that label from being a shortcut
 *  reference, or a picture's after `!`, which it is once the split leaves the `]` at the end of
 *  the split item's words. The label runs from the nearest bracket before it that no backslash
 *  escapes, a `[` that opens no code, tag or link of the words (`literalTextAt`), and holds
 *  more than blanks, its later lines read past their quotes and indent (`sourceLine`). */
function shortcutBefore(
  text: string,
  nodes: readonly Inline[],
  tree: readonly Block[],
  place: number
): boolean {
  const close = place - 1;
  const start = Math.max(nodes[0]?.position?.start.offset ?? 0, close - LABEL_MAX - 1);
  let open = close - 1;
  for (; open >= start; open--) {
    if (text[open] !== "[" && text[open] !== "]") continue;
    let slashes = 0;
    while (text[open - 1 - slashes] === "\\") slashes++;
    if (slashes % 2 === 0) break;
  }
  if (open < start || text[open] !== "[" || literalTextAt(nodes, open) === undefined) {
    return false;
  }
  let label = "";
  for (let from = open + 1; from < close; ) {
    const end = Math.min(lineEndAt(text, from), close);
    label += text.slice(from, end);
    if (end === close) break;
    label += "\n";
    const next = text.indexOf("\n", end) + 1;
    from = Math.max(next, sourceLine(text, next).contentStart);
  }
  return /\S/.test(label) && definedLabels(tree).has(labelIdentifier(label));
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

/** What the split item's line ends with after the words the split leaves, which end at the cut of
 *  `words` (`wordsCut`): the backslash that keeps a backslash before them words, a code span's code
 *  before its closing delimiter, and the marks' closing delimiters as `split` spells them
 *  (`markSplit`), around the blanks before the caret that a link keeps inside its brackets, the
 *  marks inside it closing before them; or the run of hard breaks the item keeps, with the closing
 *  delimiters before it and after it (`CarriedRun`). At the start of a later line the split takes
 *  the place of its line break at `breakAt`, and of the spaces and tabs CommonMark drops around it.
 *  Any other blanks before it stay: a link holds them, and a flanking mark, which closes before
 *  Unicode whitespace, leaves them after its closing delimiters. */
function leftLineEnd(
  text: string,
  context: SplitContext,
  words: WordsCut,
  breakAt: number | undefined,
  split: MarkSplit
): string {
  const { marks, place } = context;
  const { backslash, carried, codeBreak, cut } = words;
  if (carried !== undefined) {
    const closers = splitDelimiters(text, carried.closed, split).closers;
    const after =
      carried.after === undefined ? "[]()" : splitDelimiters(text, carried.after, split).closers;
    return `${carried.backslash}${closers}${carried.between}${after}`;
  }
  const before =
    breakAt === undefined
      ? text.slice(cut, place)
      : text.slice(cut, breakAt).replace(/[ \t]+$/, "");
  const { innerClosers, linkClosers } = splitDelimiters(text, marks, split);
  return `${backslash}${codeBreak}${innerClosers}${before}${linkClosers}`;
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
  const open = inner?.kind === "code" ? inner.open : "";
  if (inner?.kind !== "code" || outerOpeners !== "" || box !== undefined) {
    return { edits: [], open };
  }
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
 *  paragraph. The literal words at the cut that are no delimiter runs keep their reading
 *  (`textEscapes`).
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
 *  goes on that line (`oneLine`), whose closing fence then opens none, or an escaped literal run
 *  they open with already reads as words (`restEscaped`). The line the split leaves is one too
 *  (`left`, `leftOpening`), and so is each line of the paragraph's run under the new item's first
 *  line that a table GFM read before the key did not hold as a row (`rows`). Each slice read here
 *  but the words before a later line's line break lies on the split's line, so none holds a line
 *  break.
 *
 *  The delimiters the key writes stand beside one another and beside the person's, where GFM can
 *  read them as other marks, as `**` that closes emphasis in emphasis reads as strong, and a
 *  literal run of `*`, `_` or `~` at the cut can pair once its neighbours change. How each side
 *  writes the marks the split stands in and those that close or open right beside its delimiters,
 *  and the backslashes the literal runs beside them take, is `markSplit`'s, from the paragraph's
 *  run table (`runs`), with the characters that stand right beside those delimiters on each side
 *  and whether the escape pass will put a backslash before the new item's words, which open block
 *  syntax (`openingEscaped`): the person's own spelling wherever GFM reads every mark so, and else
 *  the fewest changes that do. Its changes to the person's bytes before the cut go in among the
 *  edits, those after it among the escapes. */
export function splitInWords(text: string, context: SplitContext): SplitOutcome {
  const { box, emptyBox, inner, intent, leftLine, lineEnd, linkAt, marks, newMarker } = context;
  const { nodes, padding, place, runEnd, table, token } = context;
  const { blanks, breakAt, resume } = inWordsPlace(text, context);
  const leftWords = wordsCut(text, context, breakAt);
  if (leftWords === undefined) return undefined;
  const { carried, cut } = leftWords;
  const { inPadding, kept, keepsBlanks, writtenWidth } = keptBlanks(context, blanks);
  const reopenLater = inner !== undefined && inner.kind !== "code" && resume === lineEnd;
  const reopen =
    reopenLater && marks.length > linkAt + 1 ? wordsAfterLine(text, lineEnd, /^\s*/) : undefined;
  const oneLine =
    (keepsBlanks || inPadding > 0) && !reopenLater ? codeSpansPastLine(text, nodes, resume) : [];
  const bare = inner === undefined && box === undefined && !oneLine.some((s) => s.start === resume);
  // What follows the closing delimiters, and what stands before the opening ones, on each side.
  const linked = carried === undefined ? linkAt !== -1 : carried.after !== undefined;
  const between =
    carried?.between ??
    (breakAt === undefined
      ? text.slice(cut, place)
      : text.slice(cut, breakAt).replace(/[ \t]+$/, ""));
  const split = cutDelimiters(text, context, {
    after: linked ? "" : (between[0] ?? ""),
    before: linkAt !== -1 || reopen !== undefined ? "" : (kept.at(-1) ?? ""),
    cut,
    innerAfter: between[0] ?? "]",
    innerBefore: reopen === undefined ? (kept.at(-1) ?? "[") : "\n",
    marks,
    openingEscaped:
      bare &&
      /^[*_~`]/.test(text[resume] ?? "") &&
      blockSyntaxEscape(text.slice(resume, lineEnd), `${token}${padding}${kept}`) !== undefined,
    resume: reopen ?? resume,
  });
  const { linkOpeners, openers } = split;
  const outerOpeners = openers.slice(
    0,
    openers.length - (inner?.kind === "code" ? inner.open.length : 0)
  );
  const code = reopenedCode(text, context, resume, outerOpeners);
  const reopened = `${outerOpeners}${code.open}`;
  const resumed = `${linkOpeners}${kept}${reopenLater ? "" : reopened.slice(linkOpeners.length)}`;
  const { bracket, escapes } = textEscapes(text, context, resume);
  const leftEnd = leftLineEnd(text, context, leftWords, breakAt, split.spelling);
  const line = `${leftEnd}${newMarker}${emptyBox}`;
  const inside = openers.slice(linkOpeners.length);
  // The bracket's backslash and the changes to the person's delimiters before the cut go in there.
  const beforeCut = [...split.before, ...(bracket === undefined ? [] : [bracket])];
  // With no blank first, the words typed there take the marks the new item's words open with,
  // but the editor's code mark does not reach words typed right before the code; the changes the
  // split makes to the delimiters there move the caret with them. Where the marks open on a later
  // line (`reopenLater`), the kept whitespace holds more than spaces and tabs, so it is never
  // empty. Blanks a link holds follow its opening delimiters, before the caret, and a caret inside
  // the padding stands before every opener.
  const past = afterOpeners(text, nodes, resume);
  const moved = lengthened(
    split.escapes.filter((edit) => edit.start >= resume && edit.end <= past)
  );
  const opens =
    kept === "" && inPadding === 0
      ? outerOpeners.length + past - resume + moved
      : linkOpeners.length - inPadding;
  const restEscaped = split.escapes.some(
    (edit) => edit.start === resume && edit.text.startsWith("\\")
  );
  const newWords: LineOpenings["newWords"] =
    bare && !restEscaped ? { at: resume, marker: `${token}${padding}${kept}` } : undefined;
  // The run's next line goes on in the new item under its first line, the words after the split;
  // a row of a table GFM read before the key stays one.
  const rows =
    table !== undefined && runEnd > lineEnd
      ? rowsOutsideTables(text, table, text.indexOf("\n", lineEnd) + 1, runEnd)
      : [];
  const edits = [
    ...leftLine.edits,
    ...beforeCut,
    { end: resume, start: cut, text: `${line}${resumed}` },
  ].sort((a, b) => a.start - b.start);
  return {
    form: {
      edits,
      escapes: [
        ...split.escapes,
        ...escapes,
        ...oneLine.map((span) => codeOnOneLine(text, span, span.start)),
        ...code.edits,
      ],
      intent,
      lineCaret: cut + line.length + lengthened(beforeCut) + opens,
      openings: {
        left: leftOpening(text, context, cut, leftEnd),
        newWords,
        rows,
      },
      reopens: reopen === undefined ? [] : [{ end: reopen, start: reopen, text: inside }],
      writtenWidth,
    },
    kind: "form",
  };
}
