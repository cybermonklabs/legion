import { decodeNamedCharacterReference } from "decode-named-character-reference";

import { sourceLine } from "./textarea-list-box-reading";
import type { SourceEdit } from "./textarea-list-edits";
import { type Block, type Inline, lineEndAt, lineStart } from "./textarea-list-reading";
import { holdsBlocks } from "./textarea-list-tree";

/**
 * Where the list keys put a caret or a selection's end inside an item's words, as the Proof editor
 * does, and how the newline key's split treats the words on each side of it: the marks it closes
 * and opens again, the literal delimiters and the backslashes that would read otherwise at a new
 * edge, and the hard breaks it keeps. It plans no edit.
 */

/** A delimiter character of strong and emphasis, `*` or `_`, or of strikethrough, `~`. */
export type Delimiter = "*" | "_" | "~";

/** The delimiter character that stands at `at` in `text` (`Delimiter`); undefined for any other. */
export function delimiterAt(text: string, at: number): Delimiter | undefined {
  const char = text[at];
  return char === "*" || char === "_" || char === "~" ? char : undefined;
}

/** `delimiters` with each `*` written `_` and each `_` written `*`. */
export function otherDelimiter(delimiters: string): string {
  return delimiters.replace(/[*_]/g, (char) => (char === "*" ? "_" : "*"));
}

/** A mark of an item's words that the newline key closes before its new line and opens again
 *  after its new marker: strong, emphasis, strikethrough, a link written `[words](address)`, a
 *  full reference link `[words][label]`, whose two parts keep the label and so the address, or a
 *  code span, from `start` to `end`. `open` is its source up to its words and `close` its source
 *  after them; a code span's words leave out the space CommonMark strips from each of its ends.
 *  `flanking` says whether GFM's flanking rules bind its delimiters, as they bind strong's,
 *  emphasis' and strikethrough's, which open before no Unicode whitespace and close after none;
 *  a link's brackets and a code span's backticks open and close beside any. `delimiter` is the
 *  character of those flanking delimiters, and none for a link or a code span. */
export interface Mark {
  readonly start: number;
  readonly end: number;
  readonly wordsStart: number;
  readonly wordsEnd: number;
  readonly open: string;
  readonly close: string;
  readonly code: boolean;
  readonly flanking: boolean;
  readonly delimiter: Delimiter | undefined;
}

/** Whether CommonMark strips a space from each end of a code span's code `code`: it has a space
 *  or a line ending at both ends and is not all of them. */
export function stripsSpace(code: string): boolean {
  return /^[ \r\n]/.test(code) && /[ \r\n]$/.test(code) && /[^ \r\n]/.test(code);
}

/** The mark `node` is (`Mark`), or undefined for any other node of a paragraph's words. */
function markOf(text: string, node: Inline): Mark | undefined {
  const start = node.position?.start.offset;
  const end = node.position?.end.offset;
  if (start === undefined || end === undefined) return undefined;
  let wordsStart: number;
  let wordsEnd: number;
  if (node.type === "inlineCode") {
    const fence = /^`*/.exec(text.slice(start, end))?.[0].length ?? 0;
    const pad = stripsSpace(codeBetween(text, start + fence, end - fence)) ? 1 : 0;
    wordsStart = start + fence + pad;
    wordsEnd = end - fence - pad;
  } else if (
    node.type === "strong" ||
    node.type === "emphasis" ||
    node.type === "delete" ||
    (node.type === "link" && text[start] === "[") ||
    (node.type === "linkReference" && node.referenceType === "full")
  ) {
    // A link's words start right after its `[`: GFM drops the blanks that end a line in them, so
    // its first node can start past them, while the editor's words start at the `[`.
    wordsStart =
      node.type === "link" || node.type === "linkReference"
        ? start + 1
        : (node.children[0]?.position?.start.offset ?? start + 1);
    wordsEnd = node.children.at(-1)?.position?.end.offset ?? wordsStart;
  } else {
    return undefined;
  }
  const flanking = node.type === "strong" || node.type === "emphasis" || node.type === "delete";
  return {
    close: text.slice(wordsEnd, end),
    code: node.type === "inlineCode",
    delimiter: flanking ? delimiterAt(text, start) : undefined,
    end,
    flanking,
    open: text.slice(start, wordsStart),
    start,
    wordsEnd,
    wordsStart,
  };
}

/** The first of the words `nodes` whose source, from `start` to `end`, `holds` reads as holding
 *  the place its caller looks for, each caller saying whether a node's edges count; undefined
 *  where none does. */
function nodeAt(
  nodes: readonly Inline[],
  holds: (start: number, end: number) => boolean
): Inline | undefined {
  return nodes.find(({ position }) => {
    const start = position?.start.offset;
    const end = position?.end.offset;
    return start !== undefined && end !== undefined && holds(start, end);
  });
}

/** The outermost strong, emphasis or strikethrough among the words `nodes`, at any depth, that
 *  ends at `at` (`end`) or starts there; undefined where none does. */
export function markAtEdge(
  text: string,
  nodes: readonly Inline[],
  at: number,
  end: boolean
): Mark | undefined {
  const node = nodeAt(nodes, (start, stop) =>
    end ? start < at && at <= stop : start <= at && at < stop
  );
  if (node === undefined) return undefined;
  const mark = markOf(text, node);
  if (mark?.flanking === true && (end ? mark.end === at : mark.start === at)) return mark;
  return "children" in node ? markAtEdge(text, node.children, at, end) : undefined;
}

/** Where the newline key splits the words `nodes` of an item's first paragraph for a caret at
 *  `offset`, which stands in no construct the list keys keep whole (`unitEdge`), and the
 *  marks it splits there (`Mark`), outermost first. The editor has no place in a mark's
 *  delimiters, and the edges of marked words are places outside the mark: an offset in an opening
 *  delimiter or at the start of the marked words moves before the mark, and one at their end or
 *  in a closing delimiter after it. */
export function splitMarks(text: string, nodes: readonly Inline[], offset: number) {
  let place = offset;
  let level = nodes;
  const marks: Mark[] = [];
  for (;;) {
    const node = nodeAt(level, (start, end) => start < place && place < end);
    // Text and a line break hold no mark, and a unit no place.
    const mark = node === undefined ? undefined : markOf(text, node);
    if (node === undefined || mark === undefined) return { marks, place };
    if (place <= mark.wordsStart || place >= mark.wordsEnd) {
      // The place next to the mark can stand at the edge of an outer mark's words.
      place = place <= mark.wordsStart ? mark.start : mark.end;
      marks.length = 0;
      level = nodes;
    } else {
      marks.push(mark);
      if (!("children" in node)) return { marks, place };
      level = node.children;
    }
  }
}

/** The run of literal emphasis or strikethrough delimiters that `offset` splits inside the words
 *  `nodes`, or none. Text, not a mark, holds the run: cutting its length can change CommonMark's
 *  delimiter pairing, so the two parts can need escaping to stay the same literal characters. */
function literalDelimiterRun(
  text: string,
  nodes: readonly Inline[],
  offset: number
): readonly [number, number] | undefined {
  const node = nodeAt(nodes, (start, end) => start < offset && offset < end);
  if (node === undefined) return undefined;
  if (node.type !== "text") {
    return "children" in node ? literalDelimiterRun(text, node.children, offset) : undefined;
  }
  const char = text[offset];
  if (char !== text[offset - 1] || !/[*_~]/.test(char)) return undefined;
  const [start, end] = delimiterRun(
    text,
    char,
    [offset, offset],
    [node.position?.start.offset ?? offset, node.position?.end.offset ?? offset]
  );
  return start < offset ? [start, end] : undefined;
}

/** The run of the delimiter `char` in `text` that holds `held`, as far as it goes inside `within`,
 *  the text node that holds it. An escaped first delimiter is no part of the run that follows it. */
function delimiterRun(
  text: string,
  char: string,
  held: readonly [number, number],
  within: readonly [number, number]
): readonly [number, number] {
  let [start, end] = held;
  const [from, to] = within;
  while (start > from && text[start - 1] === char) start--;
  while (end < to && text[end] === char) end++;
  let escapes = 0;
  while (start - escapes > from && text[start - escapes - 1] === "\\") escapes++;
  if (escapes % 2 === 1) start++;
  return [start, end];
}

/** Whether `words`, a part of the words of the code span `mark`, read as its code with the span's
 *  own delimiters around them alone, as GFM reads a code span: a backtick at either end would join
 *  the fence, a run of as many backticks as the fence would close the span, and CommonMark strips
 *  a space from each end only where the span's own delimiters hold the space it strips. */
function codeReads(mark: Mark, words: string): boolean {
  const fence = /^`*/.exec(mark.open)?.[0].length ?? 0;
  const padded = mark.open.length > fence;
  const code = padded ? ` ${words} ` : words;
  if (/^`|`$/.test(code) || words.match(/`+/g)?.some((run) => run.length === fence)) return false;
  return stripsSpace(code) === padded;
}

/** The code GFM reads in the source of a code span from `from` to `to`: each line of it after its
 *  first, and its first where `from` starts a line, without what its containers, its quotes and
 *  its item's content column, take from that line's start. */
export function codeBetween(text: string, from: number, to: number): string {
  const lines: string[] = [];
  for (let at = from; at <= to; ) {
    const start = at === lineStart(text, at) ? Math.max(at, sourceLine(text, at).contentStart) : at;
    const end = Math.min(to, lineEndAt(text, at));
    lines.push(text.slice(Math.min(start, end), end));
    const next = text.indexOf("\n", at);
    if (next === -1 || next >= to) break;
    at = next + 1;
  }
  return lines.join("\n");
}

/** A code span among an item's words: where its source starts and ends in the box's text, the
 *  length of its fence, the run of backticks at each end (`run`), and the code GFM reads
 *  (`value`). */
export interface CodeSpan {
  readonly start: number;
  readonly end: number;
  readonly run: number;
  readonly value: string;
}

/** The code span among the words `nodes`, or inside their marks, that opens at `at` in `text`, if
 *  any; none where its end has no place in the source. */
export function codeSpanAt(
  text: string,
  nodes: readonly Inline[],
  at: number
): CodeSpan | undefined {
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
export function codePlace(text: string, span: CodeSpan, at: number) {
  const { end, run, start } = span;
  const own = codeBetween(text, start + run, end - run);
  const pad = stripsSpace(own) ? " " : "";
  const lines = span.value.split(/\r?\n/);
  if (at <= start + run) return { at: 0, line: 0, lines, pad };
  // A line ending that CommonMark strips from the code's start opens none of its lines.
  const stripped = pad !== "" && /^\r?\n/.test(own) ? 1 : 0;
  const line = text.slice(start + run, at).split("\n").length - 1 - stripped;
  const lineEnd = Math.min(lineEndAt(text, at), end - run - pad.length);
  return { at: Math.max(0, (lines[line] ?? "").length - (lineEnd - at)), line, lines, pad };
}

/** Whether the newline key's split of the code span `mark` at `offset`, inside its words, would
 *  change the code: where a part does not read as its code alone (`codeReads`, `codeBetween`);
 *  where the line the split stands on ends inside the span with no more of its words on the line,
 *  since the editor keeps that line break in the code, which the line after a new marker would
 *  not start with; where only blanks stand before the split on a later line of the span and a
 *  backtick right after them, which the new item's part would open with or end with; and where
 *  the code opens on the line after the opening delimiter, a line ending CommonMark strips, and
 *  the new item's part would not open its words bare (`bare`), as after a task's new box or
 *  another mark's opening delimiter: the key opens that part again with the delimiter and the line
 *  ending, so the rest of the split's line goes on a line of its own, outside the item's
 *  containers, where it can read as another block. */
function codeSplitChanges(text: string, mark: Mark, offset: number, bare: boolean): boolean {
  if (!bare && /[\r\n]/.test(mark.open)) return true;
  const lineEnd = text.indexOf("\n", offset);
  if (
    lineEnd !== -1 &&
    lineEnd < mark.wordsEnd &&
    /^[ \t]*\r?$/.test(text.slice(offset, lineEnd))
  ) {
    return true;
  }
  const lineFrom = lineStart(text, offset);
  if (
    lineFrom > lineStart(text, mark.start) &&
    /^[ \t]*$/.test(text.slice(sourceLine(text, lineFrom).contentStart, offset)) &&
    /^[ \t]*`/.test(text.slice(offset, lineEndAt(text, offset)))
  ) {
    return true;
  }
  const before = codeBetween(text, mark.wordsStart, offset);
  return !codeReads(mark, before) || !codeReads(mark, codeBetween(text, offset, mark.wordsEnd));
}

/** A backslash and the ASCII punctuation character it escapes, or a character reference as
 *  CommonMark reads one: `&`, then a name of up to 31 letters and digits (group 1), `#` and up to
 *  seven digits, or `#x` and up to six hexadecimal digits, then `;`. A name is a reference only
 *  where HTML names a character so (`decodeNamedCharacterReference`); an escaped `&` is no
 *  reference's start, so the escape comes first. */
const ESCAPE_OR_REFERENCE =
  /\\[!-/:-@[-`{-~]|&(?:([0-9A-Za-z]{1,31})|#[0-9]{1,7}|#[xX][0-9A-Fa-f]{1,6});/g;

/** How many characters GFM reads in the source of a text of an item's words from `from` to `to`,
 *  as a reading holds them (`outline`): an escape or a character reference as the characters it
 *  stands for, and a line ending, with the blanks around it and what the next line's containers
 *  take from its start, as the one space the Proof editor holds there. */
export function textLength(text: string, from: number, to: number): number {
  const reference = new RegExp(ESCAPE_OR_REFERENCE.source, "y");
  const ending = /[ \t]*\r?\n/y;
  let count = 0;
  for (let at = from; at < to; count++) {
    ending.lastIndex = at;
    if (ending.test(text)) {
      at = sourceLine(text, ending.lastIndex).contentStart;
      while (text[at] === " " || text[at] === "\t") at++;
      continue;
    }
    reference.lastIndex = at;
    const found = reference.exec(text);
    const name = found?.[1];
    const named = name === undefined ? undefined : decodeNamedCharacterReference(name);
    if (found !== null && named !== false) {
      count += named === undefined ? 0 : [...named].length - 1;
      at += found[0].length;
      continue;
    }
    at += (text.codePointAt(at) ?? 0) > 0xffff ? 2 : 1;
  }
  return count;
}

/** The start and end of the construct of the words `nodes` around `offset` that the list keys keep
 *  whole, as one unit, and whether it is a code span (`code`): one the Proof editor has no place
 *  inside, a picture, an inline HTML tag, a footnote reference, an escape or a character
 *  reference, which the editor holds as the one character it stands for; one whose parts the
 *  editor writes as links of their own, which the box would have to write anew, an autolink
 *  written `<address>`, a bare web address, or a collapsed `[words][]` or shortcut `[words]`
 *  reference link, whose words are its label; a link with no words at `opening`, where the item's
 *  words open, which the editor holds no place in, nor right after it, so both its edges stand at
 *  the start of the words; and a code span whose split there would change its code
 *  (`codeSplitChanges`), where its part after the split would open the new item's words bare
 *  (`bare`) or not. Undefined where `offset` stands in none, at its edges included, but for the
 *  end of a link with no words that opens the words. */
function unitAround(
  text: string,
  nodes: readonly Inline[],
  offset: number,
  bare: boolean,
  opening: number | undefined
): { readonly start: number; readonly end: number; readonly code: boolean } | undefined {
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined || offset <= start || offset > end) continue;
    if (node.type === "link" && node.children.length === 0 && start === opening) {
      return { code: false, end: start, start };
    }
    if (offset === end) continue;
    if (node.type === "text") {
      for (const found of text.slice(start, end).matchAll(ESCAPE_OR_REFERENCE)) {
        const at = start + found.index;
        if (offset <= at) break;
        const until = at + found[0].length;
        if (offset >= until) continue;
        const named = found[1];
        if (named === undefined || decodeNamedCharacterReference(named) !== false) {
          return { code: false, end: until, start: at };
        }
      }
      return undefined;
    }
    if (node.type === "inlineCode") {
      const mark = markOf(text, node);
      const inWords = mark !== undefined && mark.wordsStart < offset && offset < mark.wordsEnd;
      return inWords && codeSplitChanges(text, mark, offset, bare)
        ? { code: true, end, start }
        : undefined;
    }
    if (
      node.type === "image" ||
      node.type === "imageReference" ||
      node.type === "html" ||
      node.type === "footnoteReference" ||
      (node.type === "linkReference" && node.referenceType !== "full") ||
      (node.type === "link" && text[start] !== "[")
    ) {
      return { code: false, end, start };
    }
    return "children" in node ? unitAround(text, node.children, offset, false, opening) : undefined;
  }
  return undefined;
}

/** Where the caret stands for `offset` in the words `nodes`: inside a construct the list keys
 *  keep whole (`unitAround`), at its nearer edge, its start where both are as near; anywhere
 *  else, at `offset`. Where `afterBox`, a split there gives the new item a task's box before its
 *  words. Where `words` gives where the item's words start, past a task's box, a link with no
 *  words that opens them past the opening delimiters there (`afterOpeners`) is one such
 *  construct. */
export function unitEdge(
  text: string,
  nodes: readonly Inline[],
  offset: number,
  afterBox = false,
  words?: number
): number {
  const opening = words === undefined ? undefined : afterOpeners(text, nodes, words);
  const unit = unitAround(text, nodes, offset, !afterBox, opening);
  if (unit === undefined) return offset;
  const { end, start } = unit;
  return offset - start <= end - offset ? start : end;
}

/** Where the words typed at `offset`, the start of an item's words `nodes`, take the marks the
 *  Proof editor's typing there takes: past the opening delimiters of each strong, emphasis,
 *  strikethrough, link `[words](address)` and full reference link `[words][label]` that opens
 *  there, outermost first, and before a code span, whose mark the editor does not extend to words
 *  typed before it, and before a link with no words, which the editor holds no place in. */
export function afterOpeners(text: string, nodes: readonly Inline[], offset: number): number {
  let at = offset;
  let level = nodes;
  for (;;) {
    const node = nodeAt(level, (start, end) => start <= at && at < end);
    const mark = node === undefined || node.type === "inlineCode" ? undefined : markOf(text, node);
    if (node === undefined || mark === undefined || !("children" in node)) return at;
    if (mark.wordsStart === mark.wordsEnd) return at;
    if (mark.start === at) at = mark.wordsStart;
    else if (at < mark.wordsStart || at >= mark.wordsEnd) return at;
    level = node.children;
  }
}

/** The words of the paragraph or heading of `nodes` whose source holds `offset`, or none. */
export function wordsAt(nodes: readonly Block[], offset: number): readonly Inline[] {
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined || offset < start || offset > end) continue;
    if (node.type === "paragraph" || node.type === "heading") return node.children;
    if (holdsBlocks(node)) return wordsAt(node.children, offset);
  }
  return [];
}

/** Whether an unescaped backslash ends the words of the marks split at `cut`, the end of the
 *  innermost one's words before the caret, which start at `wordsStart` among the inline `nodes`.
 *  Such a backslash would escape the first closing delimiter put right after it, and GFM would
 *  read the marks' delimiters as words: it is a backslash of the words, which a second backslash
 *  keeps, as the editor writes it. A hard break, a backslash right before the end of a line the
 *  paragraph goes on past, ends no words here: the split item keeps it (`completedBreakRun`). A
 *  backslash that ends a bare web address belongs to the address, which a delimiter right after
 *  it ends, so it ends no words here and stays as it is. */
export function loneBackslashEnds(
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
export function literalTextAt(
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

/** Whether a run of the delimiter `char` between the characters `before` and `after` can open
 *  (`open`) or close (`close`) a mark, as micromark reads delimiters: a line's start or end is
 *  whitespace, and for `*` and `_`, another delimiter character beside the run lets it open or
 *  close on that side, where CommonMark's flanking rules alone would not. */
export function runPairing(char: Delimiter, before: string, after: string) {
  const kind = (c: string) =>
    c === "" || /\s/u.test(c) ? "space" : /[\p{P}\p{S}]/u.test(c) ? "mark" : "word";
  const b = kind(before);
  const a = kind(after);
  const open = a === "word" || (a === "mark" && b !== "word");
  const close = b === "word" || (b === "mark" && a !== "word");
  if (char === "~") return { close, open };
  const opens = open || delimiterAt(after, 0) !== undefined;
  const closes = close || delimiterAt(before, 0) !== undefined;
  if (char === "*") return { close: closes, open: opens };
  return { close: closes && (a !== "word" || !opens), open: opens && (b !== "word" || !closes) };
}

/** A literal delimiter run that a split at `at` cuts, where either part can open or close a mark
 *  beside what the key writes next to it (`runPairing`): `closer`, right after the part the split
 *  item keeps, and `opener`, right before the part the new item's words open with, each "" for a
 *  line's end or start. Cutting the run's length can change CommonMark's delimiter pairing, so the
 *  two parts then need escaping to stay the same literal characters. A run neither part of which
 *  can open or close stays the same words without escapes. */
export function literalSplitRun(
  text: string,
  nodes: readonly Inline[],
  at: number,
  closer: string,
  opener: string
): readonly [number, number] | undefined {
  const inside = literalDelimiterRun(text, nodes, at);
  const char = delimiterAt(text, at);
  if (inside === undefined || char === undefined) return undefined;
  const first = runPairing(char, text[inside[0] - 1] ?? "", closer);
  const second = runPairing(char, opener, text[inside[1]] ?? "");
  return first.open || first.close || second.open || second.close ? inside : undefined;
}

/** The run of literal emphasis or strikethrough delimiters among the words `nodes`, a link's
 *  included, that holds the character at `charAt`; undefined where none does, as where that
 *  character is escaped. */
function literalRun(
  text: string,
  nodes: readonly Inline[],
  charAt: number
): readonly [number, number] | undefined {
  const char = delimiterAt(text, charAt);
  if (char === undefined) return undefined;
  let node = nodeAt(nodes, (start, end) => start <= charAt && charAt < end);
  while (node !== undefined && node.type !== "text" && "children" in node) {
    node = nodeAt(node.children, (start, end) => start <= charAt && charAt < end);
  }
  const from = node?.type === "text" ? node.position?.start.offset : undefined;
  const to = node?.position?.end.offset;
  if (from === undefined || to === undefined) return undefined;
  const [start, end] = delimiterRun(text, char, [charAt, charAt + 1], [from, to]);
  return start > charAt ? undefined : [start, end];
}

/** The part of a literal run of `delimiter` among the words `nodes`, a link's included, that ends
 *  at `at` (`before`) or starts there, all of the run or the part a split at `at` leaves on that
 *  side (`literalRun`): where the key writes that delimiter right next to it, GFM reads the two as
 *  one run. Undefined where no such run stands there. */
export function joinedRun(
  text: string,
  nodes: readonly Inline[],
  at: number,
  delimiter: Delimiter,
  before: boolean
): readonly [number, number] | undefined {
  const charAt = before ? at - 1 : at;
  const run = text[charAt] === delimiter ? literalRun(text, nodes, charAt) : undefined;
  if (run === undefined) return undefined;
  return before ? [run[0], at] : [at, run[1]];
}

/** The part of a literal run among the words `nodes` that ends at `at` (`before`) or starts there
 *  (`literalRun`), with its whole run; undefined where none stands there. */
export function runAtEdge(
  text: string,
  nodes: readonly Inline[],
  at: number,
  before: boolean
):
  | { readonly part: readonly [number, number]; readonly run: readonly [number, number] }
  | undefined {
  const run = literalRun(text, nodes, before ? at - 1 : at);
  return run === undefined ? undefined : { part: before ? [run[0], at] : [at, run[1]], run };
}

/** The part of a literal run among the words `nodes` that ends at `at` (`before`) or starts there
 *  (`runAtEdge`), where the character `beside` that the key writes next to it, "" for a line's
 *  end or start, makes GFM read it otherwise (`runPairing`): one of the run's own character, which
 *  joins it (`joinedRun`); at the end of the words the split item keeps, one that lets the run
 *  close a mark it could not close before, as a run that can only open there stays words once the
 *  key's closing delimiter after it closes the mark it stands in; and at the start of the new
 *  item's words, one that changes whether the run can open or close while it can do either.
 *  Undefined anywhere else. */
export function edgeRun(
  text: string,
  nodes: readonly Inline[],
  at: number,
  beside: string,
  before: boolean
): readonly [number, number] | undefined {
  const edge = runAtEdge(text, nodes, at, before);
  const char = delimiterAt(text, before ? at - 1 : at);
  if (edge === undefined || char === undefined) return undefined;
  const { part, run } = edge;
  if (beside === char) return part;
  const was = runPairing(char, text[run[0] - 1] ?? "", text[run[1]] ?? "");
  if (before)
    return runPairing(char, text[run[0] - 1] ?? "", beside).close && !was.close ? part : undefined;
  const now = runPairing(char, beside, text[run[1]] ?? "");
  const changed = now.open !== was.open || now.close !== was.close;
  return changed && (now.open || now.close) ? part : undefined;
}

/** The edit that writes each delimiter of the literal run of `text` from `start` to `end` with a
 *  backslash before it, so the run reads as the same words wherever the split leaves it. */
export function escapedRun(text: string, [start, end]: readonly [number, number]): SourceEdit {
  return { end, start, text: text.slice(start, end).replace(/[*_~]/g, "\\$&") };
}

/** A parsed inline child can end at the next line's start, before that line's containers.
 *  Those containers are not part of closing syntax relocated onto the split's earlier line. */
export function relocatedClose(text: string, wordsEnd: number, end: number): string {
  return text.slice(Math.max(wordsEnd, sourceLine(text, wordsEnd).contentStart), end);
}

/** Where the words from `wordsStart` to `to` among the inline `nodes` end where the newline key
 *  ends an item's words or closes the marks it splits after them. Where `flanking`, as for
 *  strong, emphasis and strikethrough, which close after no Unicode whitespace, they end before
 *  what of it ends them; else before the spaces and tabs CommonMark drops at a line's end, as a
 *  link keeps the rest (`cut`). A backslash that ends the words left before closing delimiters,
 *  also one at the end of the paragraph's last line, which GFM reads as a word, is a backslash of
 *  the words, which keeps a second one before them (`backslash`, `loneBackslashEnds`). */
export function closingPlace(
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

/** A run of hard breaks the split item keeps (`completedBreakRun`): where it starts, each break as
 *  written up to its line break (`spellings`, a backslash or spaces), and where the words after it
 *  start (`place`). */
export interface BreakRun {
  readonly start: number;
  readonly spellings: readonly string[];
  readonly place: number;
}

/** The run of hard breaks right before `at` among the inline `nodes`, where `at` stands at the
 *  start of the words of the line after the run, or at the end of the line its last break ends,
 *  which stands after that break, its later edge where both are as near. The split item keeps the
 *  run, one break or more, and breaks need content after them to stay breaks rather than a
 *  backslash of the words or nothing. A caret before a break's source is not after that break,
 *  even when the line's container prefix maps it there. A mark's closing delimiter before `at`
 *  ends a run: breaks on its two sides are two runs, so a break right after a link is a run of
 *  its own though the link's words end with one. Each break ends at its line break, where its line
 *  ends: micromark can end it past the next line's container indent instead, as after brackets
 *  that it first tried as a reference link's label, as in `[x][a  \n  ](u)`, and the run is the
 *  same there. Undefined where no break stands right before `at`, and where a mark's closing
 *  delimiter stands between them, as where a link closes right after the run. */
export function completedBreakRun(
  text: string,
  nodes: readonly Inline[],
  at: number
): BreakRun | undefined {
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
        if (spellings.length > 0 && end < to && to <= at) spellings.length = 0;
      } else if (node.type === "break") {
        const broken = text.indexOf("\n", from) + 1;
        if (broken > at && at !== lineEndAt(text, from)) {
          spellings.length = 0;
          continue;
        }
        if (spellings.length === 0) start = from;
        spellings.push(text.slice(from, lineEndAt(text, from)));
        end = broken;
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

/** The hard break written as two or more spaces that ends the line `at` stands on, one of the
 *  inline `nodes` or of the marks among them, where `at` stands before those spaces or among them:
 *  where its spaces start and where its line ends. The Proof editor's caret stands before that
 *  break there. Undefined anywhere else, and for a backslash break, whose source stands after `at`
 *  in the words. */
export function trailingBreakAt(
  text: string,
  nodes: readonly Inline[],
  at: number
): { readonly start: number; readonly end: number } | undefined {
  for (const node of nodes) {
    const start = node.position?.start.offset;
    if (start === undefined || start > at) continue;
    if (node.type !== "break") {
      const inner = "children" in node ? trailingBreakAt(text, node.children, at) : undefined;
      if (inner !== undefined) return inner;
      continue;
    }
    const end = lineEndAt(text, start);
    if (at < end && /^[ \t]+$/.test(text.slice(start, end))) return { end, start };
  }
  return undefined;
}
