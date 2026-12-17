import type { SourceEdit } from "./textarea-list-edits";
import {
  contentIndent,
  followsParagraph,
  interruptingToken,
  type ListMarker,
  marker,
  TASK_BOX_WIDTH,
} from "./textarea-list-marker";
import { holdsBoxOrNothing, openingWords } from "./textarea-list-place";
import type { Item } from "./textarea-list-reading";

/**
 * How a key writes the marker line of an item it puts right under a paragraph line, as the Proof
 * editor writes it there, and the column the item's content then starts at.
 */

/** How a key writes the marker line of an item whose first block goes on it (`itemOpening`): the
 *  edits, where they start rewriting the line (`start`), and where the words they join onto it
 *  start (`words`), those of the innermost item where a list goes there too. */
export interface Opening {
  readonly edits: readonly SourceEdit[];
  readonly start: number;
  readonly words: number;
}

/** What the marker line of `item`, whose marker `head` reads, holds once its first block goes on
 *  it (`itemOpening`): the edits that put that block's first line there, after the marker or the
 *  box and one space, or `words` where the line already holds the item's words, and `none` where
 *  the item holds nothing more or its first block cannot go there. A list goes there where it can
 *  interrupt a paragraph, a bullet list or one numbered from 1, and its first item's line then
 *  holds words, its own or those its first block puts there in turn; its marker keeps its column
 *  past the item's content column. Over another block, a box alone is the words CommonMark reads.
 *  A box that a blank after the marker kept words on the next line, and that the marker line makes
 *  a task's box, takes its backslash with the key's other moves (`boxWordsEscapes` in
 *  `textarea-list-move.ts`). */
function markerLineOpening(
  text: string,
  item: Item,
  head: ListMarker,
  quotes: number
): Opening | "words" | "none" {
  if (!holdsBoxOrNothing(text, head)) return "words";
  const opening = openingWords(text, item, head);
  // The marker's padding, or the blanks after a box, become one space, and the line break and
  // the next line's quotes and indent go.
  const put = (padding: number, end: number, blanks = " "): Opening => ({
    edits: [
      { end: head.end, start: padding, text: blanks },
      { end, start: head.end, text: "" },
    ],
    start: padding,
    words: end,
  });
  if (head.wordsStart < head.end) {
    return opening === undefined ? "words" : put(head.wordsStart + TASK_BOX_WIDTH, opening);
  }
  if (opening !== undefined) return put(head.tokenEnd, opening);
  const first = item.children[0];
  const start = first?.position?.start.offset;
  if (start === undefined || start <= head.end || first.type !== "list") return "none";
  const inner = first.children[0];
  const innerHead = inner === undefined ? undefined : marker(text, inner, quotes);
  if (innerHead === undefined || !interruptingToken(innerHead.token)) return "none";
  const past = Math.max(0, innerHead.indent - contentIndent(head));
  const rest = markerLineOpening(text, inner, innerHead, quotes);
  if (rest === "none") return "none";
  const own = put(head.tokenEnd, innerHead.at, " ".repeat(1 + past));
  if (rest === "words") return own;
  return { ...own, edits: [...own.edits, ...rest.edits], words: rest.words };
}

/** How the item whose marker `head` reads is written where its line opens right after a paragraph
 *  that ends at `paragraphEnd` (`followsParagraph`), as the Proof editor writes it there, where its
 *  marker line holds nothing but its marker and a task's box: such a marker cannot open an item
 *  after a paragraph line, since CommonMark reads it as more of the paragraph's words, or `-` as a
 *  setext underline that makes them a heading. Where the item opens with a paragraph on the next
 *  line, or with a list that can go on the marker line, its first block's first line goes there
 *  (`- more`, `- [ ] more`, `- - kid`): the line break and the next line's indent go, and the
 *  first edit ends at the marker line's end, which then stands right before the words or the
 *  inner marker. Undefined where the line opens right after no paragraph, and where the item holds
 *  nothing more or opens with another block, such as code, a quote or a heading: the key then
 *  moves the marker line as it stands, and the read-back refuses a move that the paragraph would
 *  take in. Undefined too for a box alone over another block, which CommonMark reads as words, and
 *  for a marker after another on its line. */
export function itemOpening(
  text: string,
  item: Item,
  head: ListMarker,
  paragraphEnd: number | undefined,
  quotes: number
): Opening | undefined {
  if (head.split !== undefined || !followsParagraph(text, head, paragraphEnd)) return undefined;
  const line = markerLineOpening(text, item, head, quotes);
  return line === "words" || line === "none" ? undefined : line;
}

/** The column, from the start of its line, at which the content of the item whose marker `head`
 *  reads starts once a key moves the marker `by` columns and writes `token` for it, as the parser
 *  sets its content column: past the line's quotes and the prefixes that hold the item, or, for a
 *  marker split onto a line of its own, past that line's prefix, which writes a footnote
 *  definition's label as the four columns of a later line, not as the label's own columns. */
export function movedColumn(head: ListMarker, by: number, token: string): number {
  const nextIndent = head.indent + by;
  const quoteSpace = head.needsQuoteSpace && nextIndent > 0 ? 1 : 0;
  const base = head.split === undefined ? head.baseColumn : head.split.prefix.length;
  return base + quoteSpace + contentIndent(head) + by + token.length - head.token.length;
}
