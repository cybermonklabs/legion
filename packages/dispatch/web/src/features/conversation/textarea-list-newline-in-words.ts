import { sourceLine } from "./textarea-list-box-reading";
import { codeOnOneLine, codeSpansPastLine, newItemCodeSpan } from "./textarea-list-code-span";
import type { SourceEdit } from "./textarea-list-edits";
import {
  afterOpeners,
  type BreakRun,
  closingPlace,
  codePlace,
  codeSpanAt,
  delimiterAt,
  edgeRun,
  escapedRun,
  joinedRun,
  literalSplitRun,
  literalTextAt,
  loneBackslashEnds,
  type Mark,
  markAtEdge,
  otherDelimiter,
  runAtEdge,
  runPairing,
  splitMarks,
} from "./textarea-list-inline";
import { contentIndent, newMarkerColumns } from "./textarea-list-marker";
import { blockSyntaxEscape, rowsOutsideTables } from "./textarea-list-newline-escapes";
import {
  type LineOpenings,
  type SplitContext,
  type SplitOutcome,
  splitDelimiters,
  wordsAfterLine,
} from "./textarea-list-newline-split-context";
import {
  type Inline,
  lineEndAt,
  lineStart,
  lineView,
  markdownBlocks,
  sourceLead,
} from "./textarea-list-reading";

/** The newline key's split inside an item's words, the one branch of the split that neither stands
 *  at the start of the words nor at their end. */

/** Where a split's words end (`cut`) or the new item's words start (`resume`). */
type SplitEdge = "cut" | "resume";

/** How a split writes the delimiters it closes and opens again and those beside them. Which marks
 *  it writes with the other delimiter character, `_` for `*` and `*` for `_` (`otherDelimiter`), by
 *  their starts: in the split item (`left`) both delimiters of a mark it closes there, the person's
 *  opening one and the key's closing one, or of a mark that closes right at the cut; in the new
 *  item (`right`) both delimiters of a mark it opens again there, or of a mark that opens right
 *  where its words start. And at which edges it escapes the literal run of delimiters that stands
 *  there though the key's delimiter beside it would not join it (`runs`, `runAtEdge`). */
interface Spelling {
  readonly left: ReadonlySet<number>;
  readonly right: ReadonlySet<number>;
  readonly runs: ReadonlySet<SplitEdge>;
}

/** Every delimiter as the person wrote it (`Spelling`). */
const AS_WRITTEN: Spelling = { left: new Set(), right: new Set(), runs: new Set() };

/** The most spellings a split tries after the person's own (`respellings`). */
const MAX_SPELLINGS = 64;

/** Whether `mark` is strikethrough right inside `outer`, a strikethrough. GFM reads no run of more
 *  than two tildes as strikethrough and the editor holds strikethrough in strikethrough as one
 *  mark, so each side of a split keeps one strikethrough over all of its words. */
function struckInStrike(outer: Mark | undefined, mark: Mark | undefined): mark is Mark {
  return outer?.delimiter === "~" && mark?.delimiter === "~";
}

/** The marks among the words `nodes` that close right at `at` (`end`) or open right there,
 *  outermost first, each inside the one before it (`markAtEdge`): their delimiters stand right
 *  beside those the key writes there. */
function edgeMarks(text: string, nodes: readonly Inline[], at: number, end: boolean): Mark[] {
  const marks: Mark[] = [];
  let mark = markAtEdge(text, nodes, at, end);
  while (mark !== undefined) {
    marks.push(mark);
    mark = markAtEdge(text, nodes, end ? mark.wordsEnd : mark.wordsStart, end);
  }
  return marks;
}

/** The edits of the person's own delimiters that a split writes otherwise, as `context` writes the
 *  key's (`splitDelimiters`): in the split item, the opening ones of the marks it stands in that
 *  `left` names or `dropped` leaves out, and both of each mark of `closed`, those that close at the
 *  cut, that `left` names; in the new item, the closing ones of the marks `right` names or
 *  `dropped` leaves out, and both of each mark of `opened`, those that open where its words start,
 *  that `right` names. The outermost of `closed` or `opened`, strikethrough right inside the
 *  innermost mark the split stands in, loses both its delimiters in that item (`struckInStrike`). */
function respellingEdits(
  text: string,
  context: SplitContext,
  { left, right }: Spelling,
  dropped: ReadonlySet<number>,
  [closed, opened]: readonly [readonly Mark[], readonly Mark[]]
): { readonly opening: readonly SourceEdit[]; readonly closing: readonly SourceEdit[] } {
  const { inner, marks } = context;
  const respelt = (from: number, to: number) => ({
    end: to,
    start: from,
    text: otherDelimiter(text.slice(from, to)),
  });
  const removed = (from: number, to: number) => ({ end: to, start: from, text: "" });
  const whole = (mark: Mark, edit: typeof respelt) => [
    edit(mark.start, mark.wordsStart),
    edit(mark.wordsEnd, mark.end),
  ];
  const edge = (beside: readonly Mark[], respelled: ReadonlySet<number>) =>
    beside.flatMap((mark, index) =>
      index === 0 && struckInStrike(inner, mark)
        ? whole(mark, removed)
        : respelled.has(mark.start)
          ? whole(mark, respelt)
          : []
    );
  return {
    closing: [
      ...marks.filter((m) => right.has(m.start)).map((m) => respelt(m.wordsEnd, m.end)),
      ...marks.filter((m) => dropped.has(m.start)).map((m) => removed(m.wordsEnd, m.end)),
      ...edge(opened, right),
    ],
    opening: [
      ...marks.filter((m) => left.has(m.start)).map((m) => respelt(m.start, m.wordsStart)),
      ...marks.filter((m) => dropped.has(m.start)).map((m) => removed(m.start, m.wordsStart)),
      ...edge(closed, left),
    ],
  };
}

/** The spellings a split tries after the person's own, where the delimiters it writes beside one
 *  another read otherwise (`Spelling`): the fewest changes first and, among as many, escapes of the
 *  literal runs at `runs` before marks written with the other character, and inner marks before
 *  outer ones, of `closed` and the marks of `marks` in the split item and of `opened` and those
 *  marks in the new item, strikethrough left out; at most `MAX_SPELLINGS`. */
function* respellings(
  marks: readonly Mark[],
  [closed, opened]: readonly [readonly Mark[], readonly Mark[]],
  runs: readonly SplitEdge[]
): Generator<Spelling> {
  type Unit = { readonly edge: SplitEdge } | { readonly start: number; readonly split: boolean };
  const inward = (each: readonly Mark[]) =>
    [...each].reverse().filter((mark) => mark.delimiter === "*" || mark.delimiter === "_");
  const units: Unit[] = [
    ...runs.map((edge) => ({ edge })),
    ...inward(closed).map((mark) => ({ split: true, start: mark.start })),
    ...inward(opened).map((mark) => ({ split: false, start: mark.start })),
    ...inward(marks).flatMap((mark) => [
      { split: true, start: mark.start },
      { split: false, start: mark.start },
    ]),
  ];
  let tried = 0;
  for (let size = 1; size <= units.length; size++) {
    for (const chosen of combinations(units.length, size)) {
      if (tried++ === MAX_SPELLINGS) return;
      const left = new Set<number>();
      const right = new Set<number>();
      const escaped = new Set<SplitEdge>();
      for (const unit of units.filter((_, index) => chosen.includes(index))) {
        if ("edge" in unit) escaped.add(unit.edge);
        else (unit.split ? left : right).add(unit.start);
      }
      yield { left, right, runs: escaped };
    }
  }
}

/** Each choice of `size` of the indexes from `from` below `count`, in order. */
function* combinations(count: number, size: number, from = 0): Generator<number[]> {
  if (size === 0) {
    yield [];
    return;
  }
  for (let index = from; index <= count - size; index++) {
    for (const rest of combinations(count, size - 1, index + 1)) yield [index, ...rest];
  }
}

/** A node of GFM's reading of words, as far as `markedChars` reads it. */
interface ReadNode {
  readonly type: string;
  readonly value?: string;
  readonly url?: string;
  readonly identifier?: string;
  readonly children?: readonly ReadNode[];
}

/** The characters of the words `nodes` but blanks and hard breaks, each with the marks GFM reads
 *  around it, in no order, strikethrough right inside strikethrough as one (`struckInStrike`), and
 *  the kind of a code span or an HTML tag it stands in. */
function markedChars(nodes: readonly ReadNode[], around: readonly string[] = []): string[] {
  return nodes.flatMap((node) => {
    const mark =
      node.type === "emphasis" || node.type === "strong"
        ? node.type
        : node.type === "delete"
          ? around.includes("delete")
            ? undefined
            : "delete"
          : node.type === "link"
            ? `link ${node.url}`
            : node.type === "linkReference"
              ? `reference ${node.identifier}`
              : undefined;
    const marks = mark === undefined ? around : [...around, mark];
    if (node.children !== undefined) return markedChars(node.children, marks);
    if (node.value === undefined || node.type === "break") return [];
    const kind = [...marks, ...(node.type === "text" ? [] : [node.type])].sort().join(";");
    return [...node.value].filter((char) => !/\s/u.test(char)).map((char) => `${char} ${kind}`);
  });
}

/** Whether `sides`, the words the split item keeps and those the new item takes, read as
 *  `expected`, the marked characters of the words before the split (`markedChars`). */
function readsAs(sides: readonly [string, string], expected: readonly string[]): boolean {
  const read = sides.flatMap((side) => markedChars(markdownBlocks(side) as readonly ReadNode[]));
  return read.length === expected.length && read.every((each, index) => each === expected[index]);
}

/** The words of `text` from `from` to `to` with the `edits` that stand there, and on each line after
 *  the first only from where its content starts, past its containers (`sourceLine`). */
function wordsBetween(
  text: string,
  [from, to]: readonly [number, number],
  edits: readonly SourceEdit[]
): string {
  const cuts = edits.filter((edit) => edit.start >= from && edit.end <= to);
  for (let at = text.indexOf("\n", from) + 1; at > 0 && at < to; at = text.indexOf("\n", at) + 1) {
    cuts.push({ end: sourceLine(text, at).contentStart, start: at, text: "" });
  }
  let words = "";
  let at = from;
  for (const edit of cuts.sort((a, b) => a.start - b.start)) {
    if (edit.start < at) continue;
    words += `${text.slice(at, edit.start)}${edit.text}`;
    at = edit.end;
  }
  return `${words}${text.slice(at, to)}`;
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
 *  the old paragraph, goes after the run. Each mark's closing delimiters are those `context`
 *  writes (`respelling`, `splitDelimiters`). */
function breakRunCut(text: string, context: SplitContext, completed: BreakRun): WordsCut {
  const { head, marks, nodes, respelling, words } = context;
  // The whitespace the marks inside a link cannot close after stays before the run, outside
  // them.
  const run = completed.start;
  const left = splitMarks(text, nodes, run);
  const link = marks.find(
    (mark) => mark.delimiter === undefined && !mark.code && mark.wordsStart <= run
  );
  const linkAt = link === undefined ? -1 : left.marks.findIndex((m) => m.start === link.start);
  // A link whose words the run opens holds it, though the run's start stands before the link.
  const opened = link !== undefined && linkAt === -1;
  const before = link === undefined ? left.marks : opened ? [] : left.marks.slice(linkAt + 1);
  const from = opened ? run : left.place;
  const last = before.at(-1);
  const closing =
    last === undefined
      ? undefined
      : closingPlace(text, nodes, last.wordsStart, from, last.delimiter !== undefined);
  const cut = closing?.cut ?? from;
  const { closers } = splitDelimiters(text, before, respelling);
  const prefix = sourceLead(sourceLine(text, head.at), words);
  const breaks = completed.spellings.map((spelling) => `${spelling}\n${prefix}`).join("");
  const after =
    link === undefined
      ? "[]()"
      : splitDelimiters(text, marks.slice(0, marks.indexOf(link) + 1), respelling).closers;
  const backslash = closing?.backslash ?? "";
  const carried = `${backslash}${closers}${text.slice(cut, from)}${breaks}${after}`;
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
  breakAt: number | undefined
): WordsCut | { readonly kind: "replan"; readonly at: number } | undefined {
  const { boxEnd, completed, inner, nodes, place } = context;
  if (completed !== undefined) return breakRunCut(text, context, completed);
  const words = { backslash: "", carried: undefined, kind: "cut" } as const;
  if (breakAt !== undefined && inner?.code) {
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
      return { at: inner.start, kind: "replan" };
    }
    const backslash = inner === undefined ? "" : closing.backslash;
    return { ...words, backslash, codeBreak: "", cut: closing.cut };
  }
  if (inner !== undefined && !inner.code) {
    const before = text.slice(inner.wordsStart, place);
    // A link keeps every blank before the caret inside its brackets.
    const flanking = inner.delimiter !== undefined;
    const cut = inner.wordsStart + (flanking ? before.trimEnd() : before).length;
    const backslash = loneBackslashEnds(text, nodes, inner.wordsStart, cut) ? "\\" : "";
    return { ...words, backslash, codeBreak: "", cut };
  }
  return { ...words, codeBreak: "", cut: place };
}

/** The escapes of the literal words at the split inside the words, after the cut `words`, where
 *  the key writes `opener` right before the new item's words: the literal run of emphasis or
 *  strikethrough delimiters the split cuts, outside code and where neither a run of hard breaks
 *  nor a later line's line break (`breakAt`) stands at the caret (`literal`, `literalSplitRun`),
 *  where the words the split leaves end at its start, or else, there or after a run of hard
 *  breaks, the literal run those words end with at the cut, which what the key writes right after
 *  it (`closer`) would join or let open or close a mark (`edgeRun`); whether the new item's words
 *  open with an escaped run (`restEscaped`): the cut run's rest, or the literal run they open with
 *  at `resume`, which `opener` would join or let open or close a mark; a backslash before a
 *  literal `]` right before the caret, where `[` follows it and no backslash escapes it already
 *  (`bracket`); and, in `escapes`, that escaped run, a backslash before the colon of an `http:` or
 *  `https:` address, or the dot of `www.`, that the new item's words open with at `resume`
 *  (`literalTextAt`), and where the innermost mark's delimiter written again right before those
 *  words can both open and close (`runPairing`), as between punctuation or beside a delimiter of
 *  another character, the literal rest of the run that holds that mark's closing delimiter
 *  (`escapedRun`). Changing the run's length or what stands beside it can make delimiters pair that
 *  GFM read as literal words before the split, and the split can expose `][` or an address that
 *  GFM would read otherwise. `opening` is the new item's line before its words; at each edge that
 *  `forced` names, the literal run that stands there is escaped as well (`runAtEdge`), and
 *  `unescaped` names the edges where such a run stands and stays as written. */
function literalEscapes(
  text: string,
  context: SplitContext,
  [breakAt, resume]: readonly [number | undefined, number],
  words: WordsCut,
  opening: string,
  forced: ReadonlySet<SplitEdge>
): {
  readonly literal: readonly [number, number] | undefined;
  readonly restEscaped: boolean;
  readonly bracket: SourceEdit | undefined;
  readonly escapes: readonly SourceEdit[];
  readonly unescaped: readonly SplitEdge[];
} {
  const { completed, inner, innerClosers, lineEnd, linkClosers, nodes, place } = context;
  const escapes: SourceEdit[] = [];
  const opener = opening.at(-1) ?? "";
  const closer =
    (words.carried ?? `${innerClosers}${text.slice(words.cut, place)}${linkClosers}`)[0] ?? "";
  const plain = completed === undefined && breakAt === undefined && !inner?.code;
  const cutRun = plain ? literalSplitRun(text, nodes, place, closer, opener) : undefined;
  const ending =
    plain || completed !== undefined ? runAtEdge(text, nodes, words.cut, true) : undefined;
  const literal =
    cutRun ??
    (ending === undefined
      ? undefined
      : (edgeRun(text, nodes, words.cut, closer, true) ??
        (forced.has("cut") ? ending.part : undefined)));
  // Where the split stands inside the run, the new item's words open with its escaped rest.
  const starting = cutRun === undefined ? runAtEdge(text, nodes, resume, false) : undefined;
  const opened =
    cutRun === undefined
      ? (edgeRun(text, nodes, resume, opener, false) ??
        (forced.has("resume") ? starting?.part : undefined))
      : ([place, cutRun[1]] as const);
  const restEscaped = opened !== undefined;
  if (opened !== undefined) escapes.push(escapedRun(text, opened));
  const unescaped: SplitEdge[] = [
    ...(ending !== undefined && literal === undefined ? (["cut"] as const) : []),
    ...(starting !== undefined && opened === undefined ? (["resume"] as const) : []),
  ];
  // A delimiter opened again that can close too makes a closing run longer than the mark's own
  // closing delimiter close nothing (CommonMark's rule of 3).
  const char = delimiterAt(opener, 0);
  let reopened = 0;
  while (char !== undefined && opening[opening.length - 1 - reopened] === char) reopened++;
  const pairing =
    char === undefined
      ? undefined
      : runPairing(
          char,
          opening[opening.length - 1 - reopened] ?? "",
          restEscaped ? "\\" : (text[resume] ?? "")
        );
  const rest =
    pairing?.open === true && pairing.close && inner?.delimiter !== undefined
      ? joinedRun(text, nodes, inner.end, inner.delimiter, false)
      : undefined;
  if (rest !== undefined) escapes.push(escapedRun(text, rest));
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
  return { bracket, escapes, literal, restEscaped, unescaped };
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
 *  cuts a literal run of delimiters or the words end with one that the closing delimiters would
 *  join (`literal`), the part the item keeps, escaped, before all the closing delimiters; or that
 *  part and then the run of hard breaks the item keeps and what closes after it (`carried`). At
 *  the start of a later line the split takes the place of its line break at `breakAt`, and of the
 *  spaces and tabs CommonMark drops around it. Any other blanks before it stay: a link holds them,
 *  and a flanking mark, which closes before Unicode whitespace, leaves them after its closing
 *  delimiters. */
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
  // The blanks between the escaped run and the caret stay after the marks that close before them.
  const escapedEnd = literal === undefined ? cut : Math.min(literal[1], place);
  const escaped = escapedRun(text, [cut, escapedEnd]).text;
  if (carried !== undefined) return `${escaped}${carried}`;
  const before =
    breakAt === undefined
      ? text.slice(cut, place)
      : text.slice(cut, breakAt).replace(/[ \t]+$/, "");
  if (literal === undefined)
    return `${backslash}${codeBreak}${innerClosers}${before}${linkClosers}`;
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
 *  goes on that line (`oneLine`), whose closing fence then opens none, or an escaped literal run
 *  they open with already reads as words (`restEscaped`). The line the split leaves is one too
 *  (`left`, `leftOpening`), and so is each line of the paragraph's run under the new item's first
 *  line that a table GFM read before the key did not hold as a row (`rows`). Each slice read here
 *  but the words before a later line's line break lies on the split's line, so none holds a line
 *  break.
 *
 *  The delimiters the key writes stand beside one another and beside the person's, where GFM can
 *  read them as other marks, as `**` that closes emphasis in emphasis reads as strong. The split
 *  writes every delimiter as the person did where GFM reads each side's words with every mark
 *  they had (`readsAs`), and otherwise the first spelling that does (`respellings`), or, where
 *  none does, the person's own. */
export function splitInWords(text: string, context: SplitContext): SplitOutcome {
  const own = spelledSplit(text, context, AS_WRITTEN);
  if (own.sides === undefined) return own.outcome;
  const expected = markedChars(context.nodes);
  if (readsAs(own.sides, expected)) return own.outcome;
  for (const spelling of respellings(context.marks, [own.closed, own.opened], own.unescaped)) {
    const split = spelledSplit(text, context, spelling);
    if (split.sides !== undefined && readsAs(split.sides, expected)) return split.outcome;
  }
  return own.outcome;
}

/** The split inside the words with its delimiters written as `spelling` says (`splitInWords`),
 *  with the marks that close at its cut (`closed`) and open where the new item's words start
 *  (`opened`), the edges where a literal run of delimiters stays as written (`unescaped`), and,
 *  where it writes or stands beside a delimiter of `*` or `_`, the words of the paragraph it splits
 *  on each side (`sides`, `wordsBetween`). */
function spelledSplit(
  text: string,
  context: SplitContext,
  spelling: Spelling
): {
  readonly outcome: SplitOutcome;
  readonly closed: readonly Mark[];
  readonly opened: readonly Mark[];
  readonly unescaped: readonly SplitEdge[];
  readonly sides?: readonly [string, string];
} {
  const dropped = new Set(
    context.marks
      .filter((mark, index) => struckInStrike(context.marks[index - 1], mark))
      .map((mark) => mark.start)
  );
  const spelled: SplitContext = {
    ...context,
    ...splitDelimiters(text, context.marks, (mark, closing) =>
      dropped.has(mark.start)
        ? "none"
        : (closing ? spelling.left : spelling.right).has(mark.start)
          ? "other"
          : "same"
    ),
  };
  const { box, emptyBox, inner, intent, leftLine, lineEnd, linkOpeners, newMarker } = spelled;
  const { nodes, openers, padding, runEnd, table, token } = spelled;
  const { blanks, breakAt, resume } = inWordsPlace(text, spelled);
  const leftWords = wordsCut(text, spelled, breakAt);
  if (leftWords?.kind !== "cut")
    return { closed: [], opened: [], outcome: leftWords, unescaped: [] };
  const { inPadding, kept, keepsBlanks, writtenWidth } = keptBlanks(spelled, blanks);
  const reopenLater = inner !== undefined && !inner.code && resume === lineEnd;
  const outerOpeners = openers.slice(0, openers.length - (inner?.code ? inner.open.length : 0));
  const code = reopenedCode(text, spelled, resume, outerOpeners);
  const reopened = `${outerOpeners}${code.open}`;
  const resumed = `${linkOpeners}${kept}${reopenLater ? "" : reopened.slice(linkOpeners.length)}`;
  const newOpening = `${newMarker}${emptyBox}${resumed}`;
  const { bracket, escapes, literal, restEscaped, unescaped } = literalEscapes(
    text,
    spelled,
    [breakAt, resume],
    leftWords,
    newOpening,
    spelling.runs
  );
  const cut = literal === undefined ? leftWords.cut : literal[0];
  const flanking = inner?.delimiter !== undefined;
  const closed = flanking ? edgeMarks(text, nodes, cut, true) : [];
  const opened = flanking ? edgeMarks(text, nodes, resume, false) : [];
  const { closing, opening } = respellingEdits(text, spelled, spelling, dropped, [closed, opened]);
  const leftEnd = leftLineEnd(text, spelled, leftWords, cut, breakAt, literal);
  const line = `${leftEnd}${newMarker}${emptyBox}`;
  const inside = openers.slice(linkOpeners.length);
  const reopen = reopenLater && inside !== "" ? wordsAfterLine(text, lineEnd, /^\s*/) : undefined;
  const oneLine =
    (keepsBlanks || inPadding > 0) && !reopenLater ? codeSpansPastLine(text, nodes, resume) : [];
  // The bracket's backslash goes in before the cut, and the delimiters a split leaves out of the
  // split item come out there.
  const shift =
    (bracket === undefined ? 0 : bracket.text.length) +
    opening.reduce((sum, edit) => sum + edit.text.length - (edit.end - edit.start), 0);
  // With no blank first, the words typed there take the marks the new item's words open with,
  // but the editor's code mark does not reach words typed right before the code; the delimiters
  // the split leaves out there are none of them. Where the marks open on a later line
  // (`reopenLater`), the kept whitespace holds more than spaces and tabs, so it is never empty.
  // Blanks a link holds follow its opening delimiters, before the caret, and a caret inside the
  // padding stands before every opener.
  const past = afterOpeners(text, nodes, resume);
  const skipped = closing
    .filter((edit) => edit.start >= resume && edit.end <= past)
    .reduce((sum, edit) => sum + edit.end - edit.start - edit.text.length, 0);
  const opens =
    kept === "" && inPadding === 0
      ? outerOpeners.length + past - resume - skipped
      : linkOpeners.length - inPadding;
  const newWords: LineOpenings["newWords"] =
    inner === undefined &&
    box === undefined &&
    !restEscaped &&
    !oneLine.some((span) => span.start === resume)
      ? { at: resume, marker: `${token}${padding}${kept}` }
      : undefined;
  // The run's next line goes on in the new item under its first line, the words after the split;
  // a row of a table GFM read before the key stays one.
  const rows =
    table !== undefined && runEnd > lineEnd
      ? rowsOutsideTables(text, table, text.indexOf("\n", lineEnd) + 1, runEnd)
      : [];
  const edits = [
    ...leftLine.edits,
    ...opening,
    ...(bracket === undefined ? [] : [bracket]),
    { end: resume, start: cut, text: `${line}${resumed}` },
  ].sort((a, b) => a.start - b.start);
  const written = [
    ...escapes,
    ...closing,
    ...oneLine.map((span) => codeOnOneLine(text, span, span.start)),
    ...code.edits,
  ];
  const outcome: SplitOutcome = {
    form: {
      edits,
      escapes: written,
      intent,
      lineCaret: cut + line.length + shift + opens,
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
  const starred = [...context.marks, ...closed, ...opened].some(
    (mark) => mark.delimiter === "*" || mark.delimiter === "_"
  );
  const from = nodes[0]?.position?.start.offset;
  const to = nodes.at(-1)?.position?.end.offset;
  if (!starred || from === undefined || to === undefined) {
    return { closed, opened, outcome, unescaped };
  }
  // The lines the split writes hold the containers of their own lines, which GFM reads apart.
  const unprefixed = (words: string) => words.replace(/\n[ \t>]*/g, "\n");
  const all = [...opening, ...(bracket === undefined ? [] : [bracket]), ...written];
  const sides = [
    `${wordsBetween(text, [from, cut], all)}${unprefixed(leftEnd)}`,
    `${unprefixed(resumed)}${wordsBetween(text, [resume, to], all)}`,
  ] as const;
  return { closed, opened, outcome, sides, unescaped };
}
