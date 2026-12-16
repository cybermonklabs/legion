import { boxBlocks } from "./textarea-list-box-reading";
import type { NewlineEdit } from "./textarea-list-edits";
import {
  blankStart,
  followsParagraph,
  innerLead,
  interruptsParagraph,
  type ListMarker,
  markerAt,
  markerLine,
  probeAfter,
  quotedBlankLine,
} from "./textarea-list-marker";
import { caretLineItem } from "./textarea-list-place";
import { holdsTwoMarkers, lineStart, withProbes } from "./textarea-list-reading";
import type { Located } from "./textarea-list-tree";

/**
 * Typing planning: the edit for words typed or put in at the start of an item's words where the
 * item opens, on its own marker line, with the marker of its sublist's first item, as after the
 * first `- ` of `- - Bravo`. Catching the box's inputs and making the edit is
 * `textarea-list-keys.ts`'s.
 */

/** Whether the item `found`, whose marker `head` reads, has its words start at `place` and its
 *  content open right there with its sublist. */
function opensSublist({ found, head }: { found: Located; head: ListMarker }, place: number) {
  const sublist = found.item.children[0];
  return (
    head.wordsStart === place &&
    sublist?.type === "list" &&
    sublist.children[0]?.position?.start.offset === place
  );
}

/** Where typing at `caret` writes the words of an item whose content opens, on its own marker
 *  line, with the marker of the first item of its sublist, as after the first `- ` of `- - Bravo`
 *  (`listTypingEdit`): the start of the caret's line, `start`, the start of those words, `place`,
 *  the inner marker that stands there, `inner`, and whether the outer item's line stands right
 *  under a paragraph's words that its marker, once words follow it, cannot interrupt
 *  (`underWords`, `interruptsParagraph`), as a number other than 1 cannot. Undefined anywhere
 *  else. */
function sublistOpening(text: string, caret: number) {
  const start = lineStart(text, caret);
  const end = text.indexOf("\n", start);
  if (!holdsTwoMarkers(text.slice(start, end === -1 ? text.length : end))) return undefined;
  const candidate = markerLine(text, start);
  if (candidate === undefined) return undefined;
  // Nomination reads the line alone; only the whole-box reading below admits its containers.
  const place = Math.max(caret, candidate.wordsStart);
  const next = markerAt(text, place);
  if (next?.at !== place) return undefined;
  // The item whose words start at the place, an inner one where three markers share the line.
  let located = caretLineItem(text, start, place);
  if (located === undefined) return undefined;
  if (!opensSublist(located, place)) {
    // CommonMark read the marker at the place as the item's words: an empty item's marker, with
    // a blank and nothing after it, is probed.
    const words = located.found.item.children[0];
    if (
      words?.type !== "paragraph" ||
      words.position?.start.offset !== place ||
      next.padding === "" ||
      !blankStart(next)
    ) {
      return undefined;
    }
    // The probe goes in after the place, so the offsets up to it are the same in both sources.
    const probed = boxBlocks(withProbes(text, [probeAfter(next)]).source);
    located = caretLineItem(text, start, place, probed);
    if (
      located === undefined ||
      !opensSublist(located, place) ||
      located.found.parent === undefined
    ) {
      return undefined;
    }
  }
  const inner = markerAt(text, place, located.found.quotes);
  if (inner === undefined) return undefined;
  const { found, head } = located;
  const above =
    found.previous === undefined && found.before?.type === "paragraph"
      ? found.before.position?.end.offset
      : undefined;
  const underWords = !interruptsParagraph(head) && followsParagraph(text, head, above);
  return { inner, place, start, underWords };
}

/** What typing `data` at `caret` writes where the caret stands at the start of the words of an
 *  item whose content opens, on its own marker line, with the marker of the first item of its
 *  sublist, as after the first `- ` of `- - Bravo`. A caret before those words on their line, at
 *  its start or in its indent, quote prefix, marker or padding, stands at their start too, as the
 *  list keys read it (`itemPlace`): the Proof editor has no place before them. The Proof editor's
 *  item holds an empty paragraph before that sublist, and the words typed there go into it. So
 *  the box writes the words of `data` at the start of the item's words, keeping what stands
 *  before them on the line, and moves the inner marker to a line of its own, inside the line's
 *  quotes and at the column it stood at, the item's content column, so the sublist stays where it
 *  was (`innerLead`). Where the inner item cannot start right after the typed words' line
 *  (`interruptsParagraph`), a blank line, inside the quotes, goes between them, as the editor
 *  writes one, so it stays an item. Where the outer item's line stands right under a paragraph's
 *  words that its marker, a number other than 1, cannot interrupt once the words are typed, a
 *  blank line, inside the quotes, goes before that line too, as the editor writes one, so the
 *  typed words stay that item's and do not join the paragraph above (`underWords`). Each line of
 *  the words after their first goes in at the inner marker's column too, inside the line's
 *  quotes, and an empty one as the quotes alone, so every line of the words stays in the outer
 *  item and the inner item stays under it. The edit puts the text it replaces back as it was, so
 *  its undo gives back the text as it was. The caret ends after the words.
 *
 *  An empty inner item, its marker and a blank with nothing after them, cannot interrupt a
 *  paragraph, and CommonMark reads it as the outer item's words where the outer item's line
 *  continues a paragraph, as in `- Alpha\n  - - ` that Tab leaves of `- Alpha\n- - `, where the
 *  editor's item still holds the empty paragraph and the sublist. Where the outer item's first
 *  paragraph starts with that marker, the line is read again with words put after the marker
 *  (`probeAfter`), as the list keys read a bare marker, and the sublist kept only where the
 *  outer item stands in another item. A line CommonMark reads as no item, such as a rule, stays
 *  as it is, and a dash with no blank after it stays words: it is also how a dash typed as a
 *  word reads (`sublistOpening`).
 *
 *  Markdown holds no blanks at the start of an item's words: blanks after its marker widen the
 *  marker's padding, and five of them make the words code, and blanks before the marker move it;
 *  either way the item's columns change, and with them the items the line and the lines under it
 *  stand in. Nor can an item's words start with an empty line. The Proof editor reads a paste as
 *  Markdown, which drops both. So the empty lines that start `data`, the blanks on them and the
 *  blanks that start its words go, and the words start on the marker line. Blanks alone, typed
 *  or put in there, add nothing: their edit puts nothing in and leaves the caret where it was.
 *
 *  Undefined anywhere else, where the typing is the browser's own, and for `data` of line breaks
 *  with no words, or of nothing. */
export function listTypingEdit(text: string, caret: number, data: string): NewlineEdit | undefined {
  const wordsStart = data.search(/[^ \t\r\n]/);
  if (wordsStart === -1 && !/^[ \t]+$/.test(data)) return undefined;
  const opening = sublistOpening(text, caret);
  if (opening === undefined) return undefined;
  if (wordsStart === -1) return { caret, end: caret, start: caret, text: "" };
  const { inner, place, start, underWords } = opening;
  const lead = innerLead(text, start, inner);
  const blankLine = quotedBlankLine(text, start, inner);
  const [first, ...later] = data.slice(wordsStart).split(/\r\n?|\n/);
  const words = later.reduce(
    (lines, line) => `${lines}\n${line === "" ? blankLine.slice(0, -1) : lead + line}`,
    first
  );
  const blank = interruptsParagraph(inner) ? "" : blankLine;
  const from = underWords ? start : place;
  const before = underWords ? `${blankLine}${text.slice(start, place)}` : "";
  return {
    caret: from + before.length + words.length,
    end: place,
    start: from,
    text: `${before}${words}\n${blank}${lead}`,
  };
}
