import { sourceLine } from "./textarea-list-box-reading";
import { otherDelimiter } from "./textarea-list-inline";
import { boxSpelledAt, opensWithBlockOpener, TASK_BOX_WIDTH } from "./textarea-list-marker";
import {
  changesNeeded,
  keptLeavingOut,
  nestsInKind,
  paragraphAt,
} from "./textarea-list-newline-runs";
import { type Inline, lineEndAt, markdownBlocks } from "./textarea-list-reading";

/** The bytes of the paragraph a split cuts, as check 1 of the newline key's contract
 *  (`boxReadsIntent`) judges them (`bytesKeptAcross`): the readings compare the words run by run
 *  (`textarea-list-newline-runs.ts`), and two spellings that read the same pass them, so this
 *  rule decides which bytes a split may write otherwise than the person did. It is read from the
 *  reading of the text before the key and of the form alone, never from the planner: each byte
 *  stands as the person wrote it, but for what the split writes at its cut and these changes. A
 *  mark takes the other emphasis character, and a character a backslash, the characters of one run
 *  of `*`, `_`, `~` or backticks theirs together, only where that one change, undone with the
 *  form's other changes kept, makes GFM read the words otherwise, or makes the box read otherwise
 *  what GFM reads as words: a task's box that opens an item's marker line, alone or before words,
 *  a task to the box, a directive that opens a line's words, which Dispatch reads as a block or
 *  refuses, or a line of list markers alone under an item's words, a chain of empty items to it.
 *  So where one of two marks must take the other character, either may. Such a backslash stands
 *  only in the run of words with no blank at the cut or at a delimiter the split writes, in a run
 *  of `*`, `_` or `~` beside a mark the split closes or opens or one that ends right where the
 *  split item's words end or starts right where the new item's start, in an earlier backtick
 *  string as long as the left part of one the cut divides, and at a line's start where it could
 *  open block syntax, but a `>` four or more columns past the line's containers, with the rest of
 *  the run of `*`, `_`, `~` or backticks it opens; the escape pass
 *  puts the empty link `[]()` before an HTML tag that opens a line instead. The split may leave
 *  out blanks at the end of the split item's words, the delimiters of a mark that holds nothing
 *  but a hard break before the cut, a strikethrough's right inside a strikethrough beside the cut,
 *  and the fewest emphases' or strongs' beside the cut that a mark of their kind further out still
 *  gives their words, this last only where no spelling of the marks beside the cut on that side,
 *  each with the person's character or the other, keeps every mark. A code span that opens the new
 *  item's words, or that the cut stands in, is one unit, whose code the readings judge, and one
 *  that goes on past its line may go on the new item's first line, each line ending one space,
 *  which GFM reads as the same code:
 *  the key writes every such span so, as a fence of three backticks that opened the new marker
 *  line's words would open fenced code there. A plan that respells, escapes, joins or drops
 *  anything else is the plan's own error. */

/** A byte of a block's words in its text, by its offset, the line of the block it stands on, from
 *  0, its place in that line's words, and the columns of blanks before those words past the
 *  line's containers, none on the block's first line (`wordBytes`). */
interface WordByte {
  readonly at: number;
  readonly char: string;
  readonly line: number;
  readonly column: number;
  readonly indent: number;
}

/** The offset past the last of `bytes`, 0 where there are none. */
function pastBytes(bytes: readonly WordByte[]): number {
  return (bytes.at(-1)?.at ?? -1) + 1;
}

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

/** Whether the backslash `bytes[index]` escapes what the key's escape pass escapes at the start of
 *  a line of words that a split moves or writes on a new marker line: what can open block syntax
 *  right at the line's first byte (`opensWithBlockOpener`), but a `>` four or more columns past
 *  the line's containers, where neither reading opens a quote, a task's box at the block's first
 *  byte, the one place GFM reads a task, or the `.` or `)` after the digits that open the line. */
function lineEscape(bytes: readonly WordByte[], index: number): boolean {
  const { column, indent, line } = bytes[index];
  if (indent > 3 && bytes[index + 1]?.char === ">") return false;
  let end = index + 1;
  while (end < bytes.length && bytes[end].char !== "\n") end++;
  const after = bytes
    .slice(index + 1, end)
    .map((byte) => byte.char)
    .join("");
  if (column === 0) {
    return (line === 0 && boxSpelledAt(after, 0)) || opensWithBlockOpener(after, { digits: false });
  }
  const digits = index >= column ? bytes.slice(index - column, index) : [];
  return /^\d{1,9}$/.test(digits.map((byte) => byte.char).join("")) && /^[.)]/.test(after);
}

/** A mark of a paragraph's words that a split closes and opens again (`paragraphMarks`): its node,
 *  where its opening and closing delimiters stand, and the mark right outside it, by its place
 *  among the paragraph's marks (`parent`). */
interface WordMark {
  readonly node: Inline;
  readonly open: readonly [number, number];
  readonly close: readonly [number, number];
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
      if (spans !== undefined) marks.push({ ...spans, node, parent });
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

/** Whether `mark`, a mark that `cut` stands in, holds nothing but blanks and a hard break before
 *  it, also inside the marks it holds: Markdown cannot write it there with no words, so the split
 *  item keeps the break alone. */
function breakAloneBefore(mark: WordMark, cut: number): boolean {
  const leaves: Inline[] = [];
  const visit = (node: Inline) => {
    if ((node.position?.start.offset ?? cut) >= cut) return;
    if ("children" in node) node.children.forEach(visit);
    else leaves.push(node);
  };
  if ("children" in mark.node) mark.node.children.forEach(visit);
  return (
    leaves.some((leaf) => leaf.type === "break") &&
    leaves.every(
      (leaf) => leaf.type === "break" || (leaf.type === "text" && /^\s*$/u.test(leaf.value))
    )
  );
}

/** Where the words `nodes` of `text` hold an ASCII punctuation character as words, unescaped and
 *  no backslash that escapes or breaks: the offset of each, by the run of that character it stands
 *  in, from its first byte to past its last. */
function literalRuns(
  text: string,
  nodes: readonly Inline[]
): Map<number, readonly [number, number]> {
  const runs = new Map<number, readonly [number, number]>();
  const punctuation = /^[!-/:-@[-`{-~]$/;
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
          char === "\\" && (punctuation.test(text[at + 1] ?? "") || text[at + 1] === "\n");
        if (!punctuation.test(char) || slashes % 2 === 1 || escapes) {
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

/** What a split may change of the bytes of the words it cuts (`bytesAtStart`): the offsets of the
 *  characters that may take a backslash before them (`escapes`), the delimiters that may take the
 *  other emphasis character, by the mark each is a delimiter of (`respells`), the offsets of the
 *  bytes it may leave out (`drops`) and of the line breaks inside a code span it may write as one
 *  space (`joins`), and, by their place among the paragraph's marks, the emphases and strongs among
 *  those it may leave out, which it may leave out only where it needs to (`nested`, `marksKept`),
 *  with the offsets of their delimiters (`choices`). */
interface ByteChanges {
  readonly escapes: ReadonlySet<number>;
  readonly respells: ReadonlyMap<number, number>;
  readonly drops: ReadonlySet<number>;
  readonly joins: ReadonlySet<number>;
  readonly nested: readonly number[];
  readonly choices: ReadonlySet<number>;
}

/** A delimiter a form writes with the other emphasis character: where it stands in the form, and
 *  the mark it is a delimiter of, by its place among the paragraph's marks. */
interface RespelledByte {
  readonly at: number;
  readonly mark: number;
}

/** How bytes of a paragraph's words stand in a form (`bytesAtStart`): how many written bytes they
 *  take (`taken`), the delimiters written with the other emphasis character (`respelled`), where
 *  each backslash put before one of them stands (`escaped`), and the bytes left out (`dropped`),
 *  each by where it stands, or would stand, in the form, as a delimiter of a strong or emphasis
 *  does too (`places`). */
interface BytesHeld {
  readonly taken: number;
  readonly respelled: readonly RespelledByte[];
  readonly escaped: readonly number[];
  readonly dropped: ReadonlySet<number>;
  readonly places: ReadonlyMap<number, number>;
}

/** Each way `source`, bytes of a paragraph's words, stand in `written` from its byte `from` on
 *  (`BytesHeld`): each byte as it was, or with a backslash before it where `changes` allows one or
 *  the key's escape pass escapes a line's start (`lineEscape`), or after the empty link `[]()` that
 *  pass puts before an HTML tag that opens a line, as a backslash would turn the tag into text, or
 *  as the other emphasis character where `changes` allows it, or a line break as one space where
 *  it allows that, or left out where it allows that, before any other reading where `dropFirst`,
 *  as a delimiter left out can stand where the split writes one of the same character. A
 *  delimiter of `changes`' `choices` is read both ways, kept first and then left out, since only
 *  some of them may need to go. None where a byte stands otherwise. */
function* bytesAtStart(
  source: readonly WordByte[],
  written: readonly WordByte[],
  from: number,
  { choices, drops, escapes, joins, respells }: ByteChanges,
  dropFirst: boolean
): Generator<BytesHeld> {
  type Held = Omit<BytesHeld, "taken"> & {
    respelled: RespelledByte[];
    escaped: number[];
    dropped: Set<number>;
    places: Map<number, number>;
  };
  // Where `at` goes on past `byte` read as it stands in the form, recording what it changes in
  // `held`; undefined where it stands there in none of those readings.
  const read = (byte: WordByte, at: number, held: Held): number | undefined => {
    const { char } = byte;
    const here = written[at]?.char;
    const next = written[at + 1]?.char;
    const mark = respells.get(byte.at);
    if (char === "\\" && here === "\\" && next === "\\" && escapes.has(byte.at)) {
      held.escaped.push(written[at].at);
      return at + 2;
    }
    if (here === char) return at + 1;
    // A run of `*`, `_`, `~` or backticks escaped at its first character, as at a line's start, may
    // be escaped whole: a run left half-escaped can pair or fence where the whole one would not.
    const runGoesOn =
      /^[*_~`]$/.test(char) && written[at - 1]?.char === char && written[at - 2]?.char === "\\";
    if (
      here === "\\" &&
      next === char &&
      (escapes.has(byte.at) || lineEscape(written, at) || runGoesOn)
    ) {
      held.escaped.push(written[at].at);
      return at + 2;
    }
    const tag =
      char === "<" &&
      written[at]?.column === 0 &&
      written
        .slice(at, at + 5)
        .map((each) => each.char)
        .join("") === "[]()<";
    if (tag) return at + 5;
    if (mark !== undefined && here === otherDelimiter(char)) {
      held.respelled.push({ at: written[at].at, mark });
      return at + 1;
    }
    if (char !== "\n" || here !== " " || !joins.has(byte.at)) return undefined;
    let past = at + 1;
    while (written[past]?.char === " " || written[past]?.char === "\t") past++;
    return past;
  };
  function* walk(index: number, start: number, held: Held): Generator<BytesHeld> {
    let at = start;
    for (let place = index; place < source.length; place++) {
      const byte = source[place];
      const stands = written[at]?.at ?? pastBytes(written);
      if (respells.has(byte.at)) held.places.set(byte.at, stands);
      const drop = () => {
        held.dropped.add(byte.at);
        held.places.set(byte.at, stands);
      };
      if (choices.has(byte.at)) {
        const kept = {
          dropped: new Set(held.dropped),
          escaped: [...held.escaped],
          places: new Map(held.places),
          respelled: [...held.respelled],
        };
        const past = read(byte, at, kept);
        if (past !== undefined) yield* walk(place + 1, past, kept);
        drop();
        yield* walk(place + 1, at, held);
        return;
      }
      const past = dropFirst && drops.has(byte.at) ? undefined : read(byte, at, held);
      if (past !== undefined) at = past;
      else if (drops.has(byte.at)) drop();
      else return;
    }
    yield { ...held, taken: at - from };
  }
  yield* walk(0, from, { dropped: new Set(), escaped: [], places: new Map(), respelled: [] });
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
interface SplitBytes {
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
interface CutWords {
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
  const beside = (mark: WordMark) =>
    spanning.includes(mark) || mark.close[1] === leftEdge || mark.open[0] === rightEdge;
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
      spanning.includes(outer) &&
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
  for (const mark of spanning.filter((each) => breakAloneBefore(each, cut))) {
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
  return { choices, drops, escapes, joins, nested, respells };
}

/** The bytes of the delimiters on `side` of `marks`, marks of `words` (`CutWords`), each with its
 *  mark and whether `respells` lets it take the other emphasis character (`DelimiterByte`). */
function delimiterBytes(
  { marks: all, whole }: CutWords,
  respells: ReadonlyMap<number, number>,
  marks: readonly WordMark[],
  side: "open" | "close"
): DelimiterByte[] {
  return marks.flatMap((mark) =>
    whole
      .filter((byte) => byte.at >= mark[side][0] && byte.at < mark[side][1])
      .map((byte) => ({
        char: byte.char,
        mark: all.indexOf(mark),
        respells: respells.has(byte.at),
      }))
  );
}

/** Whether the changes a side of a split makes, `respelled` and `escaped` (`bytesAtStart`,
 *  `windowHolds`), in `side`, its block in the form `written`, are each one the reading needs
 *  (`changesNeeded`): none to judge where it makes none or holds no block. */
function changesHold(
  written: string,
  side: WrittenWords | undefined,
  respelled: readonly RespelledByte[],
  escaped: readonly number[]
): boolean {
  return (
    side === undefined ||
    (respelled.length === 0 && escaped.length === 0) ||
    changesNeeded(written, side.span[0], side.words, respelled, escaped)
  );
}

/** An emphasis or a strong beside the cut on a side of a split, which the cut stands in or which
 *  closes or opens where the split writes: its place among the paragraph's marks, where its
 *  opening and its closing delimiters stand in the form, or would stand where the side leaves it
 *  out (`places`, `dropped`, `ByteChanges`' `nested`), and whether it is the split item's (`left`)
 *  or the new item's. */
interface SideMark {
  readonly mark: number;
  readonly places: readonly [number, number];
  readonly dropped: boolean;
  readonly left: boolean;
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
  const shown = (before: readonly WordMark[]) =>
    delimiterBytes(words, changes.respells, before, side).filter(({ char }) => !/^\s$/u.test(char));
  const written = shown(marks);
  return [...all.keys()].flatMap((index): SideMark[] => {
    const mark = all[index];
    const edge = left ? mark.close[1] === leftEdge : mark.open[0] === rightEdge;
    const kind = mark.node.type === "emphasis" || mark.node.type === "strong";
    if (!kind || (!edge && !spanning.includes(mark))) return [];
    const dropped = found.dropped.has(mark[own][0]);
    if (!spanning.includes(mark)) {
      const places = [inWords(mark.open[0]), inWords(mark.close[0])] as const;
      return [{ dropped, left, mark: index, places }];
    }
    let block = window.places[written.findIndex((each) => each.mark === index)];
    if (dropped) {
      const count = shown(
        marks.filter((each) => (left ? each.open[0] > mark.open[0] : each.open[0] < mark.open[0]))
      ).length;
      block = count === 0 ? start : window.places[count - 1] + 1;
    }
    const word = inWords(mark[own][0]);
    return [{ dropped, left, mark: index, places: left ? [word, block] : [block, word] }];
  });
}

/** How the split item's block of `split` holds the bytes of `words` before the cut, where it holds
 *  them at its start, as `changes` allows (`bytesAtStart`), and after them the split's window, with
 *  the closing delimiters of the marks the cut stands in, innermost first (`windowHolds`), each
 *  change one GFM's reading needs (`changesHold`): the emphases and strongs it leaves out
 *  (`SideMark`). Undefined where it does not hold them so. */
function leftKept(
  { left, written }: SplitBytes,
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
      if (!changesHold(written, left, [...found.respelled, ...window.respelled], found.escaped)) {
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
 *  the cut stands in, outermost first (`windowHolds`), each change one GFM's reading needs
 *  (`changesHold`): the emphases and strongs they leave out (`SideMark`). Undefined where they
 *  do not hold them so. */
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
        if (!changesHold(written, rest, [...found.respelled, ...window.respelled], found.escaped)) {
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

/** Whether the words of `split` keep every mark of the words it cut, over each character as many
 *  times, but for the emphases and strongs a side leaves out (`keptLeavingOut`), and whether the
 *  side leaves out the fewest: with any of them put back, the others still out, no spelling of the
 *  marks beside the cut there (`marks`, `SideMark`), each with the person's character or the
 *  other, keeps every other mark. They are few, and only a side that leaves a mark out is spelled
 *  so. Only words that nest an emphasis or a strong in one of its kind read otherwise here than
 *  check 1's runs read them (`keptAcross`). */
function marksKept(
  { box, cut, left, nodes, rest, text, written }: SplitBytes,
  { marks: all }: CutWords,
  marks: readonly SideMark[]
): boolean {
  if (!nestsInKind(nodes)) return true;
  const reads = (
    leftWords: readonly Inline[],
    restWords: readonly Inline[],
    drops: readonly SideMark[]
  ) =>
    keptLeavingOut(
      { box, cut, left: leftWords, nodes, rest: restWords, text },
      drops.map((drop) => ({ left: drop.left, ...all[drop.mark] }))
    );
  const leftWords = left?.words ?? [];
  const restWords = rest?.words ?? [];
  const dropped = marks.filter((each) => each.dropped);
  if (!reads(leftWords, restWords, dropped)) return false;
  const depth = (mark: number): number => {
    const { parent } = all[mark];
    return parent === undefined ? 0 : depth(parent) + 1;
  };
  for (const onLeft of [true, false]) {
    const side = onLeft ? left : rest;
    const here = dropped.filter((each) => each.left === onLeft);
    if (side === undefined) continue;
    for (let putBack = 1; putBack < 2 ** here.length; putBack++) {
      const back = here.filter((_, index) => (putBack >> index) & 1);
      const out = dropped.filter((each) => !back.includes(each));
      const beside = marks.filter((each) => each.left === onLeft && !out.includes(each));
      for (let spelling = 0; spelling < 2 ** beside.length; spelling++) {
        const writes = beside.flatMap(({ dropped: wasOut, mark, places }, index) => {
          const { open } = all[mark];
          const own = text[open[0]];
          const char = (spelling >> index) & 1 ? otherDelimiter(own) : own;
          const width = open[1] - open[0];
          const cut = wasOut ? 0 : width;
          // Openers that share a place stand outermost first, closers innermost first.
          return places.map((at, place) => ({
            at,
            cut,
            delimiters: char.repeat(width),
            order: place === 0 ? depth(mark) : -depth(mark),
          }));
        });
        // Each write puts its delimiters before those of a later one at the same place.
        const spelled = writes
          .sort((a, b) => b.at - a.at || b.order - a.order)
          .reduce(
            (each, put) =>
              `${each.slice(0, put.at)}${put.delimiters}${each.slice(put.at + put.cut)}`,
            written
          );
        const found = paragraphAt(markdownBlocks(spelled), side.span[0], undefined);
        if (found === undefined) continue;
        const kept = onLeft
          ? reads(found.words, restWords, out)
          : reads(leftWords, found.words, out);
        if (kept) return false;
      }
    }
  }
  return true;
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
  return left !== undefined && rest !== undefined && marksKept(split, words, [...left, ...rest]);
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
