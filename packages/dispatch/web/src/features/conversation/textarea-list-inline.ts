import { decodeNamedCharacterReference } from "decode-named-character-reference";

import type { Block, Inline } from "./textarea-list-source";

/**
 * Where the list keys put a caret or a selection's end inside an item's words, as the Proof editor
 * does: the marks the newline key closes and opens again (`splitMarks`), the literal delimiter
 * runs whose split parts need escaping (`literalDelimiterRun`), the constructs the keys keep
 * whole (`unitAround`, `unitEdge`), and the place past the opening delimiters of the marks the
 * words open with (`afterOpeners`). It reads the words of the tree `textarea-list-source.ts`
 * reads and plans no edit: the plans of `textarea-list-tab.ts` and `textarea-list-newline.ts` use
 * these places.
 */

/** A mark of an item's words that the newline key closes before its new line and opens again
 *  after its new marker: strong, emphasis, strikethrough, a link written `[words](address)`, a
 *  full reference link `[words][label]`, whose two parts keep the label and so the address, or a
 *  code span, from `start` to `end`. `open` is its source up to its words and `close` its source
 *  after them; a code span's words leave out the space CommonMark strips from each of its ends.
 *  `flanking` says whether GFM's flanking rules bind its delimiters, as they bind strong's,
 *  emphasis' and strikethrough's, which open before no Unicode whitespace and close after none;
 *  a link's brackets and a code span's backticks open and close beside any. */
interface Mark {
  readonly start: number;
  readonly end: number;
  readonly wordsStart: number;
  readonly wordsEnd: number;
  readonly open: string;
  readonly close: string;
  readonly code: boolean;
  readonly flanking: boolean;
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
    const pad = stripsSpace(text.slice(start + fence, end - fence)) ? 1 : 0;
    wordsStart = start + fence + pad;
    wordsEnd = end - fence - pad;
  } else if (
    node.type === "strong" ||
    node.type === "emphasis" ||
    node.type === "delete" ||
    (node.type === "link" && text[start] === "[") ||
    (node.type === "linkReference" && node.referenceType === "full")
  ) {
    wordsStart = node.children[0]?.position?.start.offset ?? start + 1;
    wordsEnd = node.children.at(-1)?.position?.end.offset ?? wordsStart;
  } else {
    return undefined;
  }
  return {
    close: text.slice(wordsEnd, end),
    code: node.type === "inlineCode",
    end,
    flanking: node.type === "strong" || node.type === "emphasis" || node.type === "delete",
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
export function literalDelimiterRun(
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
export function delimiterRun(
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

/** Whether the newline key's split of the code span `mark` at `offset`, inside its words, would
 *  change the code: where a part does not read as its code alone (`codeReads`), and where the
 *  marker line ends inside the span with no more of its words on the line, since the editor
 *  keeps that line break in the code, which the line after a new marker would not start with. */
function codeSplitChanges(text: string, mark: Mark, offset: number): boolean {
  const lineEnd = text.indexOf("\n", offset);
  if (
    lineEnd !== -1 &&
    lineEnd < mark.wordsEnd &&
    /^[ \t]*\r?$/.test(text.slice(offset, lineEnd))
  ) {
    return true;
  }
  const before = text.slice(mark.wordsStart, offset);
  return !codeReads(mark, before) || !codeReads(mark, text.slice(offset, mark.wordsEnd));
}

/** A backslash and the ASCII punctuation character it escapes, or a character reference as
 *  CommonMark reads one: `&`, then a name of up to 31 letters and digits (group 1), `#` and up to
 *  seven digits, or `#x` and up to six hexadecimal digits, then `;`. A name is a reference only
 *  where HTML names a character so (`decodeNamedCharacterReference`); an escaped `&` is no
 *  reference's start, so the escape comes first. */
const ESCAPE_OR_REFERENCE =
  /\\[!-/:-@[-`{-~]|&(?:([0-9A-Za-z]{1,31})|#[0-9]{1,7}|#[xX][0-9A-Fa-f]{1,6});/g;

/** The start and end of the construct of the words `nodes` around `offset` that the list keys keep
 *  whole, as one unit: one the Proof editor has no place inside, a picture, an inline HTML tag,
 *  an escape or a character reference, which the editor holds as the one character it stands
 *  for; one whose parts the editor writes as links of their own, which the box would have to
 *  write anew, an autolink written `<address>`, a bare web address, or a collapsed `[words][]` or
 *  shortcut `[words]` reference link, whose words are its label; and a code span whose split
 *  there would change its code (`codeSplitChanges`). Undefined where `offset` stands in none, at
 *  its edges included. */
function unitAround(
  text: string,
  nodes: readonly Inline[],
  offset: number
): readonly [number, number] | undefined {
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined || offset <= start || offset >= end) continue;
    if (node.type === "text") {
      for (const found of text.slice(start, end).matchAll(ESCAPE_OR_REFERENCE)) {
        const at = start + found.index;
        if (offset <= at) break;
        const until = at + found[0].length;
        if (offset >= until) continue;
        const named = found[1];
        if (named === undefined || decodeNamedCharacterReference(named) !== false)
          return [at, until];
      }
      return undefined;
    }
    if (node.type === "inlineCode") {
      const mark = markOf(text, node);
      const inWords = mark !== undefined && mark.wordsStart < offset && offset < mark.wordsEnd;
      return inWords && codeSplitChanges(text, mark, offset) ? [start, end] : undefined;
    }
    if (
      node.type === "image" ||
      node.type === "imageReference" ||
      node.type === "html" ||
      (node.type === "linkReference" && node.referenceType !== "full") ||
      (node.type === "link" && text[start] !== "[")
    ) {
      return [start, end];
    }
    return "children" in node ? unitAround(text, node.children, offset) : undefined;
  }
  return undefined;
}

/** Where the caret stands for `offset` in the words `nodes`: inside a construct the list keys
 *  keep whole (`unitAround`), at its nearer edge, its start where both are as near or where its
 *  end lies past `lineEnd`; anywhere else, at `offset`. */
export function unitEdge(
  text: string,
  nodes: readonly Inline[],
  offset: number,
  lineEnd = Number.POSITIVE_INFINITY
): number {
  const unit = unitAround(text, nodes, offset);
  if (unit === undefined) return offset;
  const [start, end] = unit;
  return offset - start <= end - offset || end > lineEnd ? start : end;
}

/** Where the words typed at `offset`, the start of an item's words `nodes`, take the marks the
 *  Proof editor's typing there takes: past the opening delimiters of each strong, emphasis,
 *  strikethrough, link `[words](address)` and full reference link `[words][label]` that opens
 *  there, outermost first, and before a code span, whose mark the editor does not extend to words
 *  typed before it. */
export function afterOpeners(text: string, nodes: readonly Inline[], offset: number): number {
  let at = offset;
  let level = nodes;
  for (;;) {
    const node = nodeAt(level, (start, end) => start <= at && at < end);
    const mark = node === undefined || node.type === "inlineCode" ? undefined : markOf(text, node);
    if (node === undefined || mark === undefined || !("children" in node)) return at;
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
    if (node.type === "blockquote" || node.type === "list" || node.type === "listItem") {
      return wordsAt(node.children, offset);
    }
  }
  return [];
}
