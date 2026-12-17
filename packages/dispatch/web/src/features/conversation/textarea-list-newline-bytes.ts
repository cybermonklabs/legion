import { sourceLine } from "./textarea-list-box-reading";
import { otherDelimiter } from "./textarea-list-inline";
import { TASK_BOX_WIDTH } from "./textarea-list-marker";
import {
  type ByteChanges,
  type BytesHeld,
  bytesAtStart,
  type EscapedByte,
  lineEscape,
  pastBytes,
  type RespelledByte,
  type WordByte,
} from "./textarea-list-newline-bytes-walk";
import { marksKept, type SideMark } from "./textarea-list-newline-drops";
import { changesNeeded, type EscapeGroup } from "./textarea-list-newline-runs";
import { ASCII_PUNCTUATION } from "./textarea-list-pairing";
import { type Inline, lineEndAt } from "./textarea-list-reading";

/** The bytes of the paragraph a split cuts, as check 1 of the newline key's contract
 *  (`boxReadsIntent`) judges them (`bytesKeptAcross`): the readings compare the words run by run
 *  (`textarea-list-newline-runs.ts`), and two spellings that read the same pass them, so this
 *  rule decides which bytes a split may write otherwise than the person did. It is read from the
 *  reading of the text before the key and of the form alone, never from the planner, but for how
 *  many marks a side must leave out at least, which the mark split's pass counts (`fewestDrops`,
 *  `textarea-list-newline-drops.ts`): each byte stands as the person wrote it, but for what the
 *  split writes at its cut and these changes. A mark takes the other emphasis character, and a
 *  character a backslash, only where that one change, undone with the form's other changes kept,
 *  makes GFM read the words otherwise, or the box read otherwise what GFM reads as words: a task's
 *  box that opens an item's marker line, alone or before words, a task to the box, a directive
 *  that opens a line's words, which Dispatch reads as a block or refuses, or a line of list
 *  markers alone under an item's words, a chain of empty items to it. The backslashes before the
 *  characters of one run of `*`, `_`, `~` or backticks the person wrote are one change on each
 *  side of the cut (`escapeGroups`): before all of them, or the escape pass's one before the first
 *  where the line would open block syntax there, all only where that one reads otherwise. So where
 *  one of two marks must take the other character, either may. Such a backslash stands only in the
 *  run of words with no blank at the cut or at a delimiter the split writes, in a run of `*`, `_`
 *  or `~` beside a mark the split closes or opens or one that ends right where the split item's
 *  words end or starts right where the new item's start, in an earlier backtick string as long as
 *  the left part of one the cut divides, and at a line's start where it could open block syntax,
 *  but a `>` four or more columns past the line's containers, with the rest of the run it opens;
 *  the escape pass puts the empty link `[]()` before an HTML tag that opens a line instead. The
 *  split may leave out blanks at the end of the split item's words, the delimiters of a mark that
 *  holds nothing but a hard break before the cut, a strikethrough's right inside a strikethrough
 *  beside the cut, and emphases or strongs beside the cut that a mark of their kind further out
 *  still gives their words, as GFM reads the form, only where no spelling of the marks beside the
 *  cut on that side, each with the person's character or the other, keeps every mark, and by count
 *  no more than the fewest any choice of those marks leaves out. A code span that opens the new
 *  item's words, or that the cut stands in, is one unit, whose code the readings judge; one that
 *  goes on past its line may go on the new item's first line, each line ending one space, as GFM
 *  reads the same code, and the key writes every such span so, as three backticks that opened the
 *  new marker line's words would open fenced code. A plan that changes anything else is the
 *  plan's error. */

/** The byte that stands for a whole code span whose bytes the readings judge (`spanAsOne`): no
 *  text holds it. */
const CODE_SPAN = "\u0000";

/** The bytes of the words of the block of `text` from `from` to `to` (`WordByte`): its first line
 *  from `from` on, each later line from its content as the box reads the line (`sourceLine`),
 *  past its containers' quotes, markers and indents and the blanks after them, which a move of
 *  the line changes and GFM drops, and a line break between two lines, one byte for a CR LF too,
 *  which stands where the line's CR does. A `>` that the line's containers do not take, as a lazy
 *  line's past four columns of blanks, is words. */
function wordBytes(text: string, from: number, to: number): WordByte[] {
  const bytes: WordByte[] = [];
  let start = from;
  let indent = 0;
  for (let line = 0; ; line++) {
    const end = Math.min(lineEndAt(text, start), to);
    for (let at = start; at < end; at++) {
      bytes.push({ at, char: text[at], column: at - start, indent, line });
    }
    if (end >= to) return bytes;
    bytes.push({ at: end, char: "\n", column: end - start, indent, line });
    const next = text.indexOf("\n", end) + 1;
    const { contentColumn, contentStart, pieces } = sourceLine(text, next);
    let holder = pieces.length - 1;
    while (holder >= 0 && pieces[holder].kind === "space" && pieces[holder].role === undefined) {
      holder--;
    }
    indent = contentColumn - (holder < 0 ? 0 : pieces[holder].column + pieces[holder].columns);
    start = Math.max(next, contentStart);
    while (text[start] === " " || text[start] === "\t") start++;
  }
}

/** Whether `bytes[index]` is the backslash of a hard break: an unescaped one right before a line
 *  break. */
function breakSlash(bytes: readonly WordByte[], index: number): boolean {
  if (bytes[index]?.char !== "\\" || bytes[index + 1]?.char !== "\n") return false;
  let slashes = 1;
  while (bytes[index - slashes]?.char === "\\") slashes++;
  return slashes % 2 === 1;
}

/** Whether `bytes[index]`, a byte of the words that `breaks` holds the hard breaks of, by where
 *  each starts, is a blank at a split: whitespace, a line break among it, or the backslash of a
 *  hard break (`breakSlash`), but not one GFM reads as words, as in a link's address. */
function blankByte(
  bytes: readonly WordByte[],
  index: number,
  breaks: ReadonlySet<number>
): boolean {
  return (
    /^\s$/u.test(bytes[index].char) || (breakSlash(bytes, index) && breaks.has(bytes[index].at))
  );
}

/** Where each hard break among the words `nodes`, or inside their marks, starts. */
function hardBreaks(nodes: readonly Inline[]): Set<number> {
  const breaks = new Set<number>();
  const visit = (level: readonly Inline[]) => {
    for (const node of level) {
      const start = node.position?.start.offset;
      if (node.type === "break" && start !== undefined) breaks.add(start);
      if ("children" in node) visit(node.children);
    }
  };
  visit(nodes);
  return breaks;
}

/** A mark of a paragraph's words that a split closes and opens again (`paragraphMarks`): its node,
 *  where its opening and closing delimiters stand, its place among the paragraph's marks
 *  (`index`), and the mark right outside it, by its place among them (`parent`). */
interface WordMark {
  readonly node: Inline;
  readonly open: readonly [number, number];
  readonly close: readonly [number, number];
  readonly index: number;
  readonly parent: number | undefined;
}

/** Where the delimiters of `node` stand, a mark of a paragraph's words that a split closes and
 *  opens again: strong, emphasis, strikethrough, a code span, a link written `[words](address)` or
 *  a full reference link, whose closing part runs from the end of its words; undefined for any
 *  other node. */
function markSpans(text: string, node: Inline): Pick<WordMark, "close" | "open"> | undefined {
  const start = node.position?.start.offset;
  const end = node.position?.end.offset;
  if (start === undefined || end === undefined) return undefined;
  if (
    node.type === "strong" ||
    node.type === "emphasis" ||
    node.type === "delete" ||
    node.type === "inlineCode"
  ) {
    const width =
      node.type === "emphasis"
        ? 1
        : node.type === "strong"
          ? 2
          : ((node.type === "delete" ? /^~*/ : /^`*/).exec(text.slice(start))?.[0].length ?? 0);
    return { close: [end - width, end], open: [start, start + width] };
  }
  if (
    (node.type === "link" && text[start] === "[") ||
    (node.type === "linkReference" && node.referenceType === "full")
  ) {
    const words = node.children.at(-1)?.position?.end.offset ?? start + 1;
    return { close: [words, end], open: [start, start + 1] };
  }
  return undefined;
}

/** The marks of the words `nodes` of `text` (`WordMark`), each before the marks inside it. */
function paragraphMarks(text: string, nodes: readonly Inline[]): WordMark[] {
  const marks: WordMark[] = [];
  const visit = (level: readonly Inline[], parent: number | undefined) => {
    for (const node of level) {
      const spans = markSpans(text, node);
      if (spans !== undefined) marks.push({ ...spans, index: marks.length, node, parent });
      if ("children" in node) visit(node.children, spans === undefined ? parent : marks.length - 1);
    }
  };
  visit(nodes, undefined);
  return marks;
}

/** Whether `cut` stands inside a mark's delimiters among the words `nodes` of `text`, or inside a
 *  node that no split cuts: neither a mark nor text. */
function cutInsideUnit(text: string, nodes: readonly Inline[], cut: number): boolean {
  return nodes.some((node) => {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined || start >= cut || end <= cut) return false;
    const spans = markSpans(text, node);
    if (spans === undefined) return node.type !== "text";
    if (cut < spans.open[1] || cut > spans.close[0]) return true;
    return "children" in node && cutInsideUnit(text, node.children, cut);
  });
}

/** The marks of `marks`, marks that `cut` stands in, that hold nothing but blanks and a hard break
 *  before it, also inside the marks they hold: Markdown cannot write one there with no words, so
 *  the split item keeps the break alone. The leaves of a node, which those of the marks around it
 *  hold too, are read once: whether a hard break stands among them before `cut`, and anything but
 *  blanks and hard breaks. */
function breaksAloneBefore(marks: readonly WordMark[], cut: number): WordMark[] {
  type Held = { readonly breaks: boolean; readonly other: boolean };
  const none: Held = { breaks: false, other: false };
  const held = new Map<Inline, Held>();
  const within = (nodes: readonly Inline[]): Held =>
    nodes.map(visit).reduce(
      (all, each) => ({
        breaks: all.breaks || each.breaks,
        other: all.other || each.other,
      }),
      none
    );
  const visit = (node: Inline): Held => {
    if ((node.position?.start.offset ?? cut) >= cut) return none;
    let found = held.get(node);
    if (found === undefined) {
      if ("children" in node) found = within(node.children);
      else if (node.type === "break") found = { breaks: true, other: false };
      else found = { breaks: false, other: node.type !== "text" || !/^\s*$/u.test(node.value) };
      held.set(node, found);
    }
    return found;
  };
  return marks.filter((mark) => {
    const found = "children" in mark.node ? within(mark.node.children) : none;
    return found.breaks && !found.other;
  });
}

/** Where the words `nodes` of `text` hold an ASCII punctuation character as words, unescaped and
 *  no backslash that escapes or breaks: the offset of each, by the run of that character it stands
 *  in, from its first byte to past its last. */
function literalRuns(
  text: string,
  nodes: readonly Inline[]
): Map<number, readonly [number, number]> {
  const runs = new Map<number, readonly [number, number]>();
  const visit = (level: readonly Inline[]) => {
    for (const node of level) {
      if ("children" in node) visit(node.children);
      const start = node.position?.start.offset;
      const end = node.position?.end.offset;
      if (node.type !== "text" || start === undefined || end === undefined) continue;
      // The backslashes right before `at` in this text, counted as `at` moves on, so a long run
      // of them is walked once.
      let slashes = 0;
      let at = start;
      while (at < end) {
        const char = text[at];
        const escapes =
          char === "\\" && (ASCII_PUNCTUATION.test(text[at + 1] ?? "") || text[at + 1] === "\n");
        if (!ASCII_PUNCTUATION.test(char) || slashes % 2 === 1 || escapes) {
          slashes = char === "\\" ? slashes + 1 : 0;
          at++;
          continue;
        }
        let past = at + 1;
        while (past < end && text[past] === char && char !== "\\") past++;
        for (let each = at; each < past; each++) runs.set(each, [at, past]);
        slashes = char === "\\" ? 1 : 0;
        at = past;
      }
    }
  };
  visit(nodes);
  return runs;
}

/** The offsets of the closing delimiters of every mark of the words `nodes` (`markSpans`). */
function closingBytes(text: string, nodes: readonly Inline[]): Set<number> {
  const bytes = new Set<number>();
  const visit = (level: readonly Inline[]) => {
    for (const node of level) {
      const close = markSpans(text, node)?.close;
      if (close !== undefined) for (let at = close[0]; at < close[1]; at++) bytes.add(at);
      if ("children" in node) visit(node.children);
    }
  };
  visit(nodes);
  return bytes;
}

/** A byte of the delimiters a split closes or opens at its cut (`windowHolds`): its character, and
 *  the mark it is a delimiter of, by its place among the paragraph's marks, where its character
 *  may be the other emphasis character (`respells`). */
interface DelimiterByte {
  readonly char: string;
  readonly mark: number;
  readonly respells: boolean;
}

/** The delimiters a split writes at its cut on one side (`windowHolds`): those written with the
 *  other emphasis character (`respelled`), and where each stands in the form (`places`). */
interface WindowHeld {
  readonly respelled: readonly RespelledByte[];
  readonly places: readonly number[];
}

/** How `window`, the bytes a split writes at its cut on one side of it, holds the `delimiters` the
 *  split closes or opens there (`WindowHeld`), in their order, some with the other emphasis
 *  character where they may take it, blanks, at most `blankLines` line breaks, those of the blanks
 *  that stood at the cut, as the split's own line break takes the place of one, besides those the
 *  delimiters hold, and a backslash a hard break is written as, also last, before the split's own
 *  line break, and, where `emptyLink`, the empty link `[]()` alone on the line after a hard break,
 *  which keeps a break that ends an item's words, where GFM would drop it. Undefined where it holds
 *  anything else. */
function windowHolds(
  window: readonly WordByte[],
  delimiters: readonly DelimiterByte[],
  blankLines: number,
  emptyLink: boolean
): WindowHeld | undefined {
  const shown = delimiters.filter(({ char }) => !/^\s$/u.test(char));
  const lines = blankLines + delimiters.length - shown.length;
  const respelled: RespelledByte[] = [];
  const places: number[] = [];
  let breaks = 0;
  for (let index = 0; index < window.length; index++) {
    const { at, char } = window[index];
    if (char === "\n") breaks++;
    const last = index === window.length - 1 && char === "\\" && breaks < lines;
    if (/^\s$/u.test(char) || breakSlash(window, index) || last) continue;
    if (emptyLink && window.length - index === 4) {
      const chars = window.map((byte) => byte.char).join("");
      if (chars.endsWith("[]()") && / {2,}\n$|\\\n$/.test(chars.slice(0, index))) break;
    }
    const expected = shown[places.length];
    if (expected === undefined) return undefined;
    places.push(at);
    if (expected.char === char) continue;
    if (!expected.respells || char !== otherDelimiter(expected.char)) return undefined;
    respelled.push({ at, mark: expected.mark });
  }
  return breaks <= lines && places.length === shown.length ? { places, respelled } : undefined;
}

/** The offsets of the bytes of `whole`, a paragraph's words, in each run of them with no blank that
 *  stands at one of `edges`, across it or right before or after it. */
function edgeWords(whole: readonly WordByte[], edges: ReadonlySet<number>): Set<number> {
  const offsets = new Set<number>();
  let start = 0;
  for (let index = 0; index <= whole.length; index++) {
    if (index < whole.length && !/^\s$/u.test(whole[index].char)) continue;
    const word = whole.slice(start, index);
    const first = word[0]?.at;
    const past = (word.at(-1)?.at ?? 0) + 1;
    if (first !== undefined && [...edges].some((edge) => edge >= first && edge <= past)) {
      for (const byte of word) offsets.add(byte.at);
    }
    start = index + 1;
  }
  return offsets;
}

/** A split of a paragraph as its byte rule reads it (`bytesKeptAcross`): the text before the key,
 *  the paragraph's words (`nodes`) and where they stand (`words`), the cut, the form (`written`),
 *  where the split item's block on the paragraph's first line stands in it (`left`) and where the
 *  new item's words do (`rest`), with the words of each, and whether the new item takes an
 *  unchecked box before them (`box`). */
export interface SplitBytes {
  readonly text: string;
  readonly nodes: readonly Inline[];
  readonly words: readonly [number, number];
  readonly cut: number;
  readonly written: string;
  readonly left: WrittenWords | undefined;
  readonly rest: WrittenWords | undefined;
  readonly box: boolean;
}

/** A block of a form: where it stands, and its words. */
interface WrittenWords {
  readonly span: readonly [number, number];
  readonly words: readonly Inline[];
}

/** The words a split cuts as its byte rule reads them (`cutWords`): their marks (`marks`) and
 *  those the cut stands in (`spanning`), their bytes (`whole`), those before the cut (`head`) and
 *  those from it on (`tail`), where the head's words end before the blanks at the cut (`headEnd`,
 *  and in the text `leftEdge`, past their last byte) and where the tail's start past them
 *  (`tailStart`, and in the text `rightEdge`), how many line breaks those blanks hold before the
 *  cut and after it (`leftLines`, `rightLines`), and where each hard break among them starts
 *  (`breaks`). */
export interface CutWords {
  readonly marks: readonly WordMark[];
  readonly spanning: readonly WordMark[];
  readonly whole: readonly WordByte[];
  readonly head: readonly WordByte[];
  readonly tail: readonly WordByte[];
  readonly headEnd: number;
  readonly tailStart: number;
  readonly leftEdge: number | undefined;
  readonly rightEdge: number | undefined;
  readonly leftLines: number;
  readonly rightLines: number;
  readonly breaks: ReadonlySet<number>;
}

/** The bytes of the last paragraph the rule cut (`wordBytes`), with its text and where it stands:
 *  each form of one press cuts the same paragraph of the text before the key, and once the forms'
 *  readings have taken that text's place among the box's kept readings, reading its lines again
 *  would parse it again (`sourceLine`). */
let lastWords:
  | {
      readonly text: string;
      readonly from: number;
      readonly to: number;
      readonly bytes: readonly WordByte[];
    }
  | undefined;

/** The words `split` cuts (`CutWords`). */
function cutWords({ cut, nodes, text, words: [from, to] }: SplitBytes): CutWords {
  const marks = paragraphMarks(text, nodes);
  const last = lastWords;
  const whole =
    last !== undefined && last.text === text && last.from === from && last.to === to
      ? last.bytes
      : wordBytes(text, from, to);
  lastWords = { bytes: whole, from, text, to };
  const head = whole.filter((byte) => byte.at < cut);
  const tail = whole.filter((byte) => byte.at >= cut);
  const breaks = hardBreaks(nodes);
  let headEnd = head.length;
  while (headEnd > 0 && blankByte(head, headEnd - 1, breaks)) headEnd--;
  let tailStart = 0;
  while (tailStart < tail.length && blankByte(tail, tailStart, breaks)) tailStart++;
  const spanning = marks.filter((mark) => mark.open[0] < cut && cut < mark.close[1]);
  const lines = (bytes: readonly WordByte[]) => bytes.filter((byte) => byte.char === "\n").length;
  return {
    breaks,
    head,
    headEnd,
    leftEdge: headEnd > 0 ? head[headEnd - 1].at + 1 : undefined,
    leftLines: lines(head.slice(headEnd)),
    marks,
    rightEdge: tail[tailStart]?.at,
    rightLines: lines(tail.slice(0, tailStart)),
    spanning,
    tail,
    tailStart,
    whole,
  };
}

/** What `split` may change of the bytes of `words`, the words it cuts (`ByteChanges`), as
 *  `bytesKeptAcross` says. */
function byteChanges({ cut, nodes, text }: SplitBytes, words: CutWords): ByteChanges {
  const { breaks, head, headEnd, leftEdge, marks: all, rightEdge, spanning, tail } = words;
  const flanking = (mark: WordMark) => /^(strong|emphasis|delete)$/.test(mark.node.type);
  const cutMarks = new Set(spanning);
  const beside = (mark: WordMark) =>
    cutMarks.has(mark) || mark.close[1] === leftEdge || mark.open[0] === rightEdge;
  const edges = new Set([cut]);
  if (spanning.length > 0 && leftEdge !== undefined) edges.add(leftEdge);
  if (spanning.length > 0 && rightEdge !== undefined) edges.add(rightEdge);
  const delimiterEdges = new Set<number>();
  for (const mark of all.filter((each) => flanking(each) && beside(each))) {
    delimiterEdges.add(mark.open[0]).add(mark.open[1]).add(mark.close[0]).add(mark.close[1]);
  }
  const edgeBytes = edgeWords(words.whole, edges);
  const literals = literalRuns(text, nodes);
  const escapes = new Set(
    [...literals]
      .filter(
        ([at, [start, end]]) =>
          edgeBytes.has(at) ||
          (/^[*_~]$/.test(text[at]) && (delimiterEdges.has(start) || delimiterEdges.has(end)))
      )
      .map(([at]) => at)
  );
  // The left part of a literal backtick string the cut divides can close an earlier one of its
  // length, which takes the backslashes, as a backslash inside a code span escapes nothing.
  const divided = literals.get(cut - 1);
  if (text[cut - 1] === "`" && divided !== undefined && divided[1] > cut) {
    for (const [at, [start, end]] of literals) {
      if (text[at] === "`" && end <= divided[0] && end - start === cut - divided[0])
        escapes.add(at);
    }
  }
  const respells = new Map<number, number>();
  for (const [index, mark] of all.entries()) {
    if (mark.node.type !== "strong" && mark.node.type !== "emphasis") continue;
    for (const [start, end] of [mark.open, mark.close]) {
      for (let at = start; at < end; at++) respells.set(at, index);
    }
  }
  // A strikethrough right inside one the cut stands in, beside the cut.
  const strikes = all.filter((mark) => {
    const outer = mark.parent === undefined ? undefined : all[mark.parent];
    return (
      mark.node.type === "delete" &&
      outer?.node.type === "delete" &&
      cutMarks.has(outer) &&
      "children" in outer.node &&
      outer.node.children.includes(mark.node) &&
      beside(mark)
    );
  });
  // An emphasis or a strong beside the cut that a mark of its kind further out still gives its
  // words, so leaving it out loses its words no kind.
  const covered = (mark: WordMark) => {
    for (let outer = mark.parent; outer !== undefined; outer = all[outer].parent) {
      if (all[outer].node.type === mark.node.type) return true;
    }
    return false;
  };
  const nested = [...all.keys()].filter((index) => {
    const mark = all[index];
    const kind = mark.node.type === "emphasis" || mark.node.type === "strong";
    return kind && beside(mark) && covered(mark);
  });
  const drops = new Set<number>();
  for (const mark of [...strikes, ...nested.map((index) => all[index])]) {
    for (const [start, end] of [mark.open, mark.close]) {
      for (let at = start; at < end; at++) drops.add(at);
    }
  }
  for (const mark of breaksAloneBefore(spanning, cut)) {
    for (let at = mark.open[0]; at < mark.open[1]; at++) drops.add(at);
  }
  const closing = closingBytes(text, nodes);
  for (let index = headEnd - 1; index >= 0; index--) {
    const byte = head[index];
    const blank = blankByte(head, index, breaks);
    if (!blank && !closing.has(byte.at) && !drops.has(byte.at)) break;
    if (blank) drops.add(byte.at);
  }
  // A code span of the new item's words that goes on past its line may go on that line instead,
  // each line break in it with the next line's quotes and indent one space, and the columns that
  // line holds past its containers blanks after it, which GFM reads as the same code; the
  // readings judge the code itself.
  const spans = codeSpans(nodes);
  const joins = new Set<number>();
  let span = 0;
  for (let index = words.tailStart; index < tail.length; index++) {
    const { at, char } = tail[index];
    if (char !== "\n") continue;
    while (span < spans.length && spans[span][1] <= at) span++;
    if (span < spans.length && spans[span][0] < at) joins.add(at);
  }
  const choices = new Set<number>();
  for (const index of nested) {
    for (const [start, end] of [all[index].open, all[index].close]) {
      for (let at = start; at < end; at++) choices.add(at);
    }
  }
  return { choices, drops, escapes, joins, literals, nested, respells };
}

/** The bytes of the delimiters on `side` of `marks`, marks of `words` (`CutWords`), each with its
 *  mark and whether `respells` lets it take the other emphasis character (`DelimiterByte`): for
 *  each, the words' bytes, which stand in order of their offsets, from its delimiter's start. */
function delimiterBytes(
  { whole }: CutWords,
  respells: ReadonlyMap<number, number>,
  marks: readonly WordMark[],
  side: "open" | "close"
): DelimiterByte[] {
  const bytes: DelimiterByte[] = [];
  for (const mark of marks) {
    const [start, end] = mark[side];
    let low = 0;
    for (let high = whole.length; low < high; ) {
      const middle = (low + high) >> 1;
      if (whole[middle].at < start) low = middle + 1;
      else high = middle;
    }
    for (let index = low; index < whole.length && whole[index].at < end; index++) {
      const { at, char } = whole[index];
      bytes.push({ char, mark: mark.index, respells: respells.has(at) });
    }
  }
  return bytes;
}

/** Whether the changes a side of a split makes, `respelled` and `escaped` (`bytesAtStart`,
 *  `windowHolds`, `escapeGroups`), in `side`, its block in the form `written`, are each one the
 *  reading needs (`changesNeeded`): none to judge where it makes none or holds no block. */
function changesHold(
  written: string,
  side: WrittenWords | undefined,
  respelled: readonly RespelledByte[],
  escaped: readonly EscapeGroup[]
): boolean {
  return (
    side === undefined ||
    (respelled.length === 0 && escaped.length === 0) ||
    changesNeeded(written, side.span[0], side.words, respelled, escaped)
  );
}

/** The backslashes `escaped` that a side of a split puts before bytes of the words it cuts from
 *  `from` to `to`, in `written`, that side's bytes of the form, as the reading judges them
 *  (`EscapeGroup`): those before the characters of one run of `*`, `_`, `~` or backticks the person
 *  wrote (`literals`), as far as it stands on that side, together, each other alone. Undefined
 *  where such a run takes some backslashes there but not all, but for one before its first at a
 *  line's start (`lineEscape`), which the reading judges: a run left half-escaped can pair or open
 *  a code span where the whole run could not. */
function escapeGroups(
  escaped: readonly EscapedByte[],
  written: readonly WordByte[],
  literals: ReadonlyMap<number, readonly [number, number]>,
  [from, to]: readonly [number, number]
): EscapeGroup[] | undefined {
  const groups: EscapeGroup[] = [];
  const sorted = [...escaped].sort((a, b) => a.byte - b.byte);
  for (let first = 0; first < sorted.length; ) {
    const run = /^[*_~`]$/.test(written[sorted[first].index + 1]?.char ?? "")
      ? literals.get(sorted[first].byte)
      : undefined;
    const inRun = (each: EscapedByte) => literals.get(each.byte)?.[0] === run?.[0];
    let past = first + 1;
    while (run !== undefined && past < sorted.length && inRun(sorted[past])) past++;
    const group = sorted.slice(first, past);
    first = past;
    const start = run === undefined ? group[0].byte : Math.max(run[0], from);
    const whole = run === undefined || group.length === Math.min(run[1], to) - start;
    const atLineStart =
      run !== undefined && group[0].byte === start && lineEscape(written, group[0].index);
    if (!whole && !(group.length === 1 && atLineStart)) return undefined;
    groups.push({ atLineStart, slashes: group.map((each) => each.slash), whole });
  }
  return groups;
}

/** The emphases and strongs beside the cut on a side of a split (`SideMark`), as it holds the
 *  words' bytes (`found`) and writes its window (`window`), from `start`, the delimiters of
 *  `marks` on `side`: an edge mark's two delimiters stand among the words, and one the cut stands
 *  in has its other in the window, or would have it after those of the marks it holds, or of the
 *  marks around it in the new item. */
function sideMarks(
  words: CutWords,
  changes: ByteChanges,
  found: BytesHeld,
  window: WindowHeld,
  { marks, side, start }: { marks: readonly WordMark[]; side: "open" | "close"; start: number }
): SideMark[] {
  const { leftEdge, marks: all, rightEdge, spanning } = words;
  const left = side === "close";
  const own = left ? "open" : "close";
  if (!changes.nested.some((index) => found.dropped.has(all[index][own][0]))) return [];
  const inWords = (at: number) => found.places.get(at) ?? start;
  const written = delimiterBytes(words, changes.respells, marks, side).filter(
    ({ char }) => !/^\s$/u.test(char)
  );
  const spans = new Set(spanning);
  // Where each mark's first delimiter stands among those written, and how many each writes, so the
  // delimiters of the marks opening after or before one are summed once.
  const first = new Map<number, number>();
  const writes = new Map<number, number>();
  for (const [place, each] of written.entries()) {
    if (!first.has(each.mark)) first.set(each.mark, place);
    writes.set(each.mark, (writes.get(each.mark) ?? 0) + 1);
  }
  const opening = [...marks].sort((a, b) => a.open[0] - b.open[0]);
  const sums = [0];
  for (const each of opening) sums.push(sums[sums.length - 1] + (writes.get(each.index) ?? 0));
  // How many delimiters the marks that open after `at` (left) or before it (right) write.
  const around = (at: number) => {
    let low = 0;
    for (let high = opening.length; low < high; ) {
      const middle = (low + high) >> 1;
      if (left ? opening[middle].open[0] <= at : opening[middle].open[0] < at) low = middle + 1;
      else high = middle;
    }
    return left ? sums[opening.length] - sums[low] : sums[low];
  };
  return [...all.keys()].flatMap((index): SideMark[] => {
    const mark = all[index];
    const edge = left ? mark.close[1] === leftEdge : mark.open[0] === rightEdge;
    const kind = mark.node.type === "emphasis" || mark.node.type === "strong";
    if (!kind || (!edge && !spans.has(mark))) return [];
    const dropped = found.dropped.has(mark[own][0]);
    if (!spans.has(mark)) {
      const places = [inWords(mark.open[0]), inWords(mark.close[0])] as const;
      return [{ dropped, left, mark: index, places }];
    }
    let block = window.places[first.get(index) ?? -1];
    if (dropped) {
      const count = around(mark.open[0]);
      block = count === 0 ? start : window.places[count - 1] + 1;
    }
    const word = inWords(mark[own][0]);
    return [{ dropped, left, mark: index, places: left ? [word, block] : [block, word] }];
  });
}

/** How the split item's block of `split` holds the bytes of `words` before the cut, where it holds
 *  them at its start, as `changes` allows (`bytesAtStart`), and after them the split's window, with
 *  the closing delimiters of the marks the cut stands in, innermost first (`windowHolds`), each
 *  run's backslashes together (`escapeGroups`) and each change one GFM's reading needs
 *  (`changesHold`): the emphases and strongs it leaves out (`SideMark`). Undefined where it does
 *  not hold them so. */
function leftKept(
  { cut, left, written }: SplitBytes,
  words: CutWords,
  changes: ByteChanges
): readonly SideMark[] | undefined {
  const { head, headEnd, leftLines, spanning } = words;
  const kept = head.slice(0, headEnd);
  const writtenLeft = left === undefined ? [] : wordBytes(written, ...left.span);
  for (const dropFirst of [false, true]) {
    for (const found of bytesAtStart(kept, writtenLeft, 0, changes, dropFirst)) {
      const closed = spanning.filter((mark) => !found.dropped.has(mark.open[0])).reverse();
      const window = windowHolds(
        writtenLeft.slice(found.taken),
        delimiterBytes(words, changes.respells, closed, "close"),
        leftLines,
        true
      );
      if (window === undefined) continue;
      const escaped = escapeGroups(found.escaped, writtenLeft, changes.literals, [0, cut]);
      const respelled = [...found.respelled, ...window.respelled];
      if (escaped === undefined || !changesHold(written, left, respelled, escaped)) {
        return undefined;
      }
      const start = writtenLeft[found.taken]?.at ?? pastBytes(writtenLeft);
      return sideMarks(words, changes, found, window, { marks: closed, side: "close", start });
    }
  }
  return undefined;
}

/** How the new item's words of `split` hold the bytes of `words` from the cut on, where they hold
 *  them at their end, past its unchecked box where it takes one, as `changes` allows
 *  (`bytesAtStart`), and before them the split's window, with the opening delimiters of the marks
 *  the cut stands in, outermost first (`windowHolds`), each run's backslashes together
 *  (`escapeGroups`) and each change one GFM's reading needs (`changesHold`): the emphases and
 *  strongs they leave out (`SideMark`). Undefined where they do not hold them so. */
function restKept(
  { box, cut, nodes, rest, written }: SplitBytes,
  words: CutWords,
  changes: ByteChanges
): readonly SideMark[] | undefined {
  const { rightEdge, rightLines, spanning, tail, tailStart } = words;
  // GFM reads no blank at the end of the new item's words, as it reads none at the end of the
  // paragraph's.
  const trimmed = (bytes: readonly WordByte[]) => {
    let end = bytes.length;
    while (end > 0 && /^[ \t]$/.test(bytes[end - 1].char)) end--;
    return bytes.slice(0, end);
  };
  const writtenRest = trimmed(rest === undefined ? [] : wordBytes(written, ...rest.span));
  const boxed =
    box &&
    writtenRest
      .slice(0, TASK_BOX_WIDTH)
      .map((byte) => byte.char)
      .join("") === "[ ]";
  let fresh = writtenRest.slice(boxed ? TASK_BOX_WIDTH : 0);
  let moved = trimmed(tail.slice(tailStart));
  // A code span that opens the new item's words, or that the cut stands in, may take a shorter
  // fence there, or its code on one line, as a fence of three backticks that opens a line opens
  // fenced code: its bytes are one unit, and the readings judge its code.
  const code = codeSpans(nodes).find(
    ([start, end]) => start === rightEdge || (start < cut && cut < end)
  );
  let reopened = spanning;
  if (code !== undefined) {
    moved = spanAsOne(moved, (byte) => byte.at >= Math.max(code[0], cut) && byte.at < code[1]);
    fresh = writtenSpanAsOne(fresh);
    reopened = spanning.filter((mark) => mark.open[0] !== code[0]);
  }
  for (let start = 0; start <= fresh.length; start++) {
    for (const dropFirst of [false, true]) {
      for (const found of bytesAtStart(moved, fresh, start, changes, dropFirst)) {
        if (found.taken !== fresh.length - start) continue;
        const opened = reopened.filter((mark) => !found.dropped.has(mark.close[0]));
        const window = windowHolds(
          fresh.slice(0, start),
          delimiterBytes(words, changes.respells, opened, "open"),
          rightLines,
          false
        );
        if (window === undefined) continue;
        const escaped = escapeGroups(found.escaped, fresh, changes.literals, [cut, Infinity]);
        const respelled = [...found.respelled, ...window.respelled];
        if (escaped === undefined || !changesHold(written, rest, respelled, escaped)) {
          return undefined;
        }
        const first = fresh[0]?.at ?? pastBytes(writtenRest);
        return sideMarks(words, changes, found, window, {
          marks: opened,
          side: "open",
          start: first,
        });
      }
    }
  }
  return undefined;
}

/** Whether `split` keeps the bytes of the words it cuts, as the module's header says, those before
 *  the cut in the split item's block and the others in the new item's words, its window between
 *  them (`windowHolds`); a form may leave out any change the header names. The rule reads the
 *  words once (`cutWords`), works out what the split may change of them (`byteChanges`), checks
 *  each side (`leftKept`, `restKept`), and the marks the sides keep (`marksKept`). */
export function bytesKeptAcross(split: SplitBytes): boolean {
  if (cutInsideUnit(split.text, split.nodes, split.cut)) return false;
  const words = cutWords(split);
  const changes = byteChanges(split, words);
  const left = leftKept(split, words, changes);
  const rest = left === undefined ? undefined : restKept(split, words, changes);
  const marks = left !== undefined && rest !== undefined ? [...left, ...rest] : undefined;
  return marks !== undefined && marksKept(split, words, changes.nested, marks);
}

/** Where each code span among the words `nodes`, or inside their marks, stands, in the order of
 *  the words: no two overlap. */
function codeSpans(nodes: readonly Inline[]): (readonly [number, number])[] {
  const spans: (readonly [number, number])[] = [];
  const visit = (level: readonly Inline[]) => {
    for (const node of level) {
      const start = node.position?.start.offset;
      const end = node.position?.end.offset;
      if (node.type === "inlineCode" && start !== undefined && end !== undefined) {
        spans.push([start, end]);
      }
      if ("children" in node) visit(node.children);
    }
  };
  visit(nodes);
  return spans;
}

/** `bytes` with the run of them for which `inside` holds as one byte that stands for a code
 *  span. */
function spanAsOne(bytes: readonly WordByte[], inside: (byte: WordByte) => boolean): WordByte[] {
  const first = bytes.findIndex(inside);
  if (first === -1) return [...bytes];
  let past = first;
  while (past < bytes.length && inside(bytes[past])) past++;
  return [...bytes.slice(0, first), { ...bytes[first], char: CODE_SPAN }, ...bytes.slice(past)];
}

/** `bytes`, written words, with the first code span among them as one byte (`spanAsOne`): from the
 *  first run of backticks to the next run of as many, as CommonMark reads a code span. */
function writtenSpanAsOne(bytes: readonly WordByte[]): WordByte[] {
  const run = (at: number) => {
    let end = at;
    while (bytes[end]?.char === "`") end++;
    return end - at;
  };
  const open = bytes.findIndex((byte) => byte.char === "`");
  if (open === -1) return [...bytes];
  const fence = run(open);
  for (let at = open + fence; at < bytes.length; at++) {
    if (bytes[at].char !== "`" || bytes[at - 1].char === "`") continue;
    const length = run(at);
    if (length === fence) {
      const past = at + length;
      return spanAsOne(
        bytes,
        (byte) => byte.at >= bytes[open].at && byte.at < bytes[past - 1].at + 1
      );
    }
  }
  return [...bytes];
}
