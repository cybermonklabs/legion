import { sourceLine } from "./textarea-list-box-reading";
import { otherDelimiter } from "./textarea-list-inline";
import { boxSpelledAt, opensWithBlockOpener, TASK_BOX_WIDTH } from "./textarea-list-marker";
import { inlineRuns, sameRuns } from "./textarea-list-newline-runs";
import { type Block, type Inline, lineEndAt, markdownBlocks } from "./textarea-list-reading";

/** The bytes of the paragraph a split cuts, as check 1 of the newline key's contract
 *  (`boxReadsIntent`) judges them (`bytesKeptAcross`): the readings compare the words run by run
 *  (`textarea-list-newline-runs.ts`), and two spellings that read the same pass them, so this
 *  rule decides which bytes a split may write otherwise than the person did. It is read from
 *  GFM's reading of the text before the key and from the form's bytes alone, never from the
 *  planner: each byte stands as the person wrote it, but for what the split writes at its cut and
 *  the changes named here. A mark takes the other emphasis character only where that one mark,
 *  put back with the person's own character, makes GFM read the words otherwise, so where one of
 *  two marks must take it, either may. A character takes a backslash only where a split can make
 *  GFM read it otherwise by what stands beside it: in the run of words that touches the cut or a
 *  delimiter the split writes, in a run of `*`, `_` or `~` beside a mark the split closes or
 *  opens, and at a line's start where it could open block syntax, but a `>` four or more columns
 *  past the line's containers. There a backslash passes whether or not GFM then needs it, and so
 *  does a form that leaves it out, which check 1's readings judge. A code span of the new item's
 *  words that goes on past its line may also go on its first line, each line ending one space,
 *  which GFM reads as the same code: the key writes every such span so, as a fence of three
 *  backticks that opened the new marker line's words would open fenced code there. A plan that
 *  respells, escapes, joins or drops anything else is the plan's own error. */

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
      let at = start;
      while (at < end) {
        let slashes = 0;
        while (at - slashes - 1 >= start && text[at - slashes - 1] === "\\") slashes++;
        const char = text[at];
        const escapes =
          char === "\\" && (punctuation.test(text[at + 1] ?? "") || text[at + 1] === "\n");
        if (!punctuation.test(char) || slashes % 2 === 1 || escapes) {
          at++;
          continue;
        }
        let past = at + 1;
        while (past < end && text[past] === char && char !== "\\") past++;
        for (let each = at; each < past; each++) runs.set(each, [at, past]);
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
 *  space (`joins`). */
interface ByteChanges {
  readonly escapes: ReadonlySet<number>;
  readonly respells: ReadonlyMap<number, number>;
  readonly drops: ReadonlySet<number>;
  readonly joins: ReadonlySet<number>;
}

/** A delimiter a form writes with the other emphasis character: where it stands in the form, and
 *  the mark it is a delimiter of, by its place among the paragraph's marks. */
interface RespelledByte {
  readonly at: number;
  readonly mark: number;
}

/** How `source`, bytes of a paragraph's words, stand in `written` from its byte `from` on: each
 *  byte as it was, or with a backslash before it where `changes` allows one or the key's escape
 *  pass escapes a line's start (`lineEscape`), or after the empty link `[]()` that pass puts
 *  before an HTML tag that opens a line, as a backslash would turn the tag into text, or as the
 *  other emphasis character where `changes` allows it (`respelled`), or a line break as one space
 *  where it allows that, or left out where it allows that (`dropped`), before any other reading
 *  where `dropFirst`, as a delimiter left out can stand where the split writes one of the same
 *  character; undefined where a byte stands otherwise. `taken` counts the written bytes they
 *  take. */
function bytesAtStart(
  source: readonly WordByte[],
  written: readonly WordByte[],
  from: number,
  { drops, escapes, joins, respells }: ByteChanges,
  dropFirst: boolean
):
  | {
      readonly taken: number;
      readonly respelled: readonly RespelledByte[];
      readonly dropped: ReadonlySet<number>;
    }
  | undefined {
  let at = from;
  const respelled: RespelledByte[] = [];
  const dropped = new Set<number>();
  for (const byte of source) {
    const { char } = byte;
    const here = written[at]?.char;
    const next = written[at + 1]?.char;
    const mark = respells.get(byte.at);
    if (dropFirst && drops.has(byte.at)) {
      dropped.add(byte.at);
    } else if (char === "\\" && here === "\\" && next === "\\" && escapes.has(byte.at)) {
      at += 2;
    } else if (here === char) {
      at++;
    } else if (
      here === "\\" &&
      next === char &&
      (escapes.has(byte.at) || lineEscape(written, at))
    ) {
      at += 2;
    } else if (
      char === "<" &&
      written[at]?.column === 0 &&
      written
        .slice(at, at + 5)
        .map((each) => each.char)
        .join("") === "[]()<"
    ) {
      at += 5;
    } else if (mark !== undefined && here === otherDelimiter(char)) {
      respelled.push({ at: written[at].at, mark });
      at++;
    } else if (char === "\n" && here === " " && joins.has(byte.at)) {
      at++;
      while (written[at]?.char === " " || written[at]?.char === "\t") at++;
    } else if (drops.has(byte.at)) {
      dropped.add(byte.at);
    } else {
      return undefined;
    }
  }
  return { dropped, respelled, taken: at - from };
}

/** A byte of the delimiters a split closes or opens at its cut (`windowHolds`): its character, and
 *  the mark it is a delimiter of, by its place among the paragraph's marks, where its character
 *  may be the other emphasis character (`respells`). */
interface DelimiterByte {
  readonly char: string;
  readonly mark: number;
  readonly respells: boolean;
}

/** The delimiters `window`, the bytes a split writes at its cut on one side of it, writes there
 *  with the other emphasis character (`RespelledByte`), where it holds the `delimiters` the split
 *  closes or opens there, in their order, some with the other emphasis character where they may
 *  take it, blanks, at most `blankLines` line breaks, those of the blanks that stood at the cut,
 *  as the split's own line break takes the place of one, besides those the delimiters hold, and a
 *  backslash a hard break is written as, also last, before the split's own line break, and, where
 *  `emptyLink`, the empty link `[]()` alone on the line after a hard break, which keeps a break
 *  that ends an item's words, where GFM would drop it. Undefined where it holds anything else. */
function windowHolds(
  window: readonly WordByte[],
  delimiters: readonly DelimiterByte[],
  blankLines: number,
  emptyLink: boolean
): RespelledByte[] | undefined {
  const shown = delimiters.filter(({ char }) => !/^\s$/u.test(char));
  const lines = blankLines + delimiters.length - shown.length;
  const respelled: RespelledByte[] = [];
  let breaks = 0;
  let next = 0;
  for (let index = 0; index < window.length; index++) {
    const { at, char } = window[index];
    if (char === "\n") breaks++;
    const last = index === window.length - 1 && char === "\\" && breaks < lines;
    if (/^\s$/u.test(char) || breakSlash(window, index) || last) continue;
    if (emptyLink && window.length - index === 4) {
      const chars = window.map((byte) => byte.char).join("");
      if (chars.endsWith("[]()") && / {2,}\n$|\\\n$/.test(chars.slice(0, index))) break;
    }
    const expected = shown[next++];
    if (expected === undefined) return undefined;
    if (expected.char === char) continue;
    if (!expected.respells || char !== otherDelimiter(expected.char)) return undefined;
    respelled.push({ at, mark: expected.mark });
  }
  return breaks <= lines && next === shown.length ? respelled : undefined;
}

/** Whether each mark of `respelled`, the delimiters a form `written` writes with the other
 *  emphasis character in the block that starts at `at`, whose words are `nodes`, needs it on its
 *  own: with that mark alone put back with the person's own character, the form's other
 *  respellings kept, GFM would read that block's words otherwise. */
function respellingsNeeded(
  written: string,
  at: number,
  nodes: readonly Inline[],
  respelled: readonly RespelledByte[]
): boolean {
  const runs = inlineRuns(nodes);
  for (const mark of new Set(respelled.map((each) => each.mark))) {
    const back = new Set(respelled.filter((each) => each.mark === mark).map((each) => each.at));
    const own = written
      .split("")
      .map((char, offset) => (back.has(offset) ? otherDelimiter(char) : char))
      .join("");
    const block = paragraphAt(markdownBlocks(own), at);
    if (block?.type === "paragraph" && sameRuns(inlineRuns(block.children), runs)) {
      return false;
    }
  }
  return true;
}

/** The paragraph among `blocks`, or inside the blocks that hold blocks, that starts at `at`. */
function paragraphAt(blocks: readonly Block[], at: number): Block | undefined {
  for (const block of blocks) {
    if (block.type === "paragraph" && block.position?.start.offset === at) return block;
    const inner =
      block.type !== "paragraph" && "children" in block
        ? paragraphAt(block.children as readonly Block[], at)
        : undefined;
    if (inner !== undefined) return inner;
  }
  return undefined;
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
 *  those from it on (`tail`), where the head's words end before the blanks at the cut (`headEnd`)
 *  and where the tail's start past them (`tailStart`), and where each hard break among them starts
 *  (`breaks`). */
interface CutWords {
  readonly marks: readonly WordMark[];
  readonly spanning: readonly WordMark[];
  readonly whole: readonly WordByte[];
  readonly head: readonly WordByte[];
  readonly tail: readonly WordByte[];
  readonly headEnd: number;
  readonly tailStart: number;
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
  return { breaks, head, headEnd, marks, spanning, tail, tailStart, whole };
}

/** What `split` may change of the bytes of `words`, the words it cuts (`ByteChanges`), as
 *  `bytesKeptAcross` says. */
function byteChanges({ cut, nodes, text }: SplitBytes, words: CutWords): ByteChanges {
  const { breaks, head, headEnd, marks: all, spanning, tail, tailStart, whole } = words;
  const leftEdge = headEnd > 0 ? head[headEnd - 1].at + 1 : undefined;
  const rightEdge = tail[tailStart]?.at;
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
  const edgeBytes = edgeWords(whole, edges);
  const escapes = new Set(
    [...literalRuns(text, nodes)]
      .filter(
        ([at, [start, end]]) =>
          edgeBytes.has(at) ||
          (/^[*_~]$/.test(text[at]) && (delimiterEdges.has(start) || delimiterEdges.has(end)))
      )
      .map(([at]) => at)
  );
  const respells = new Map<number, number>();
  for (const [index, mark] of all.entries()) {
    if (mark.node.type !== "strong" && mark.node.type !== "emphasis") continue;
    for (const [start, end] of [mark.open, mark.close]) {
      for (let at = start; at < end; at++) respells.set(at, index);
    }
  }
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
  const drops = new Set<number>();
  for (const mark of strikes) {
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
  const joins = new Set(
    tail
      .slice(tailStart)
      .filter(
        (byte) =>
          byte.char === "\n" &&
          codeSpanWhere(nodes, (start, end) => start < byte.at && byte.at < end) !== undefined
      )
      .map((byte) => byte.at)
  );
  return { drops, escapes, joins, respells };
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

/** Whether the split item's block of `split` holds the bytes of `words` before the cut at its
 *  start, as `changes` allows (`bytesAtStart`), and after them the split's window, with the
 *  closing delimiters of the marks the cut stands in, innermost first (`windowHolds`), each
 *  respelled mark needing its other character (`respellingsNeeded`). */
function leftKept({ left, written }: SplitBytes, words: CutWords, changes: ByteChanges): boolean {
  const { head, headEnd, spanning } = words;
  const kept = head.slice(0, headEnd);
  const blankLines = head.slice(headEnd).filter((byte) => byte.char === "\n").length;
  const writtenLeft = left === undefined ? [] : wordBytes(written, ...left.span);
  const respelled = [false, true]
    .map((dropFirst) => {
      const found = bytesAtStart(kept, writtenLeft, 0, changes, dropFirst);
      if (found === undefined) return undefined;
      const closed = spanning.filter((mark) => !found.dropped.has(mark.open[0])).reverse();
      const window = windowHolds(
        writtenLeft.slice(found.taken),
        delimiterBytes(words, changes.respells, closed, "close"),
        blankLines,
        true
      );
      return window === undefined ? undefined : [...found.respelled, ...window];
    })
    .find((each) => each !== undefined);
  return (
    respelled !== undefined &&
    (left === undefined ||
      respelled.length === 0 ||
      respellingsNeeded(written, left.span[0], left.words, respelled))
  );
}

/** Whether the new item's words of `split` hold the bytes of `words` from the cut on at their end,
 *  past its unchecked box where it takes one, as `changes` allows (`bytesAtStart`), and before
 *  them the split's window, with the opening delimiters of the marks the cut stands in, outermost
 *  first (`windowHolds`), each respelled mark needing its other character
 *  (`respellingsNeeded`). */
function restKept(
  { box, cut, nodes, rest, written }: SplitBytes,
  words: CutWords,
  changes: ByteChanges
): boolean {
  const { spanning, tail, tailStart } = words;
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
  const rightEdge = tail[tailStart]?.at;
  // A code span that opens the new item's words, or that the cut stands in, may take a shorter
  // fence there, or its code on one line, as a fence of three backticks that opens a line opens
  // fenced code: its bytes are one unit, and the readings judge its code.
  const code = codeSpanWhere(
    nodes,
    (start, end) => start === rightEdge || (start < cut && cut < end)
  );
  let reopened = spanning;
  if (code !== undefined) {
    moved = spanAsOne(moved, (byte) => byte.at >= Math.max(code[0], cut) && byte.at < code[1]);
    fresh = writtenSpanAsOne(fresh);
    reopened = spanning.filter((mark) => mark.open[0] !== code[0]);
  }
  const blankLines = tail.slice(0, tailStart).filter((byte) => byte.char === "\n").length;
  for (let start = 0; start <= fresh.length; start++) {
    for (const dropFirst of [false, true]) {
      const found = bytesAtStart(moved, fresh, start, changes, dropFirst);
      if (found === undefined || found.taken !== fresh.length - start) continue;
      const opened = reopened.filter((mark) => !found.dropped.has(mark.close[0]));
      const window = windowHolds(
        fresh.slice(0, start),
        delimiterBytes(words, changes.respells, opened, "open"),
        blankLines,
        false
      );
      if (window === undefined) continue;
      const respelled = [...found.respelled, ...window];
      return (
        rest === undefined ||
        respelled.length === 0 ||
        respellingsNeeded(written, rest.span[0], rest.words, respelled)
      );
    }
  }
  return false;
}

/** Whether `split` keeps the bytes of the words it cuts, those before the cut at the start of the
 *  split item's block and the others at the end of the new item's words, past its unchecked box
 *  where it takes one. Between them the split writes its window: blanks, the blanks of the cut
 *  moved or dropped, the closing delimiters of the marks the cut stands in, innermost first, in the
 *  split item, their opening ones, outermost first, in the new item, and a hard break moved there
 *  or written as a backslash (`windowHolds`). Blanks with nothing after them in the split item's
 *  words but closing delimiters and delimiters the split may leave out may go, as GFM reads no
 *  blank at the end of words, and so may blanks at the end of the new item's. Every other byte
 *  stands as it was, but for the changes this rule names. A strong or emphasis mark may take the
 *  other character in the delimiters the form holds of it, where that one mark, put back with the
 *  person's own character while the form's other respellings stay, makes GFM read the words
 *  otherwise (`respellingsNeeded`). An ASCII punctuation character that the words hold as words
 *  may take a backslash before it where a split can make GFM read it otherwise by what stands
 *  beside it, whether or not GFM then needs the backslash: in the run of words with no blank that
 *  touches the cut or a delimiter the split writes, whose neighbours the split changes, in a run
 *  of `*`, `_` or `~` that touches a delimiter of a mark the cut stands in or beside where the
 *  split writes, as GFM reads a delimiter run, a bracket or a link's address by its neighbours,
 *  and at a line's start where the key's escape pass escapes what could open block syntax there,
 *  but a `>` four or more columns past the line's containers (`lineEscape`). A form may leave out
 *  any of these changes: check 1's readings judge the words without it. A mark the cut stands in
 *  that holds nothing but a hard break before it (`breakAloneBefore`) may lose its delimiters in
 *  the split item, and a strikethrough right inside a strikethrough the cut stands in, which the
 *  cut stands in or which closes or opens where the split writes the outer one's delimiters, may
 *  lose its own, as GFM reads no run of more than two tildes as one. And a code span that opens
 *  the new item's words, or that the cut stands in, is one unit there, whose code the readings
 *  judge, and a line break in any other code span of the new item's words may be one space, as
 *  the key writes such a span on one line, which GFM reads as the same code. The rule reads the
 *  words once (`cutWords`), works out what the split may change of them (`byteChanges`), and
 *  checks each side (`leftKept`, `restKept`). */
export function bytesKeptAcross(split: SplitBytes): boolean {
  if (cutInsideUnit(split.text, split.nodes, split.cut)) return false;
  const words = cutWords(split);
  const changes = byteChanges(split, words);
  return leftKept(split, words, changes) && restKept(split, words, changes);
}

/** Where the first code span among the words `nodes`, or inside their marks, for whose start and
 *  end `test` holds, stands. */
function codeSpanWhere(
  nodes: readonly Inline[],
  test: (start: number, end: number) => boolean
): readonly [number, number] | undefined {
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (
      node.type === "inlineCode" &&
      start !== undefined &&
      end !== undefined &&
      test(start, end)
    ) {
      return [start, end];
    }
    const inner = "children" in node ? codeSpanWhere(node.children, test) : undefined;
    if (inner !== undefined) return inner;
  }
  return undefined;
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
