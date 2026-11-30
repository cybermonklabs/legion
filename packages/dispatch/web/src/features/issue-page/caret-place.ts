import type { Point } from "./node-caret";

/**
 * The places in a block of a row's editor that `node-caret.ts` puts the caret at: the first and the
 * last place of the block a caret can stand at, and the place a press on the row's drawn words
 * lands at in the editor's text (`placeAt`), from the press as `spec-filter/pressed-words.ts`'s
 * `pressInWords` reads it (`CaretAt`).
 */

export { firstPlace, lastPlace, placeAt };

/** A press on the row's words: where it was on screen, its count of the editor's characters before
 *  it - its text, and each hard break and the start of each paragraph after the first as one "\n" -
 *  the word pressed as drawn, read the same way, and `after`, where the caret goes past the count's
 *  place: `"text"` where the press began a drawn text after anything counted - text, a "\n", or an
 *  atom, which counts as no character - and the caret goes into that text; `"atoms"` where it fell
 *  past an atom with no text between, and the caret goes right after the atoms that follow the
 *  count's place, before whatever comes next - a hard break, the block's end, or text. */
export type CaretAt = Readonly<{
  x: number;
  y: number;
  offset: number;
  word?: Word;
  after?: "text" | "atoms";
}>;
type Word = readonly [before: string, word: string, following: string, into: number];

/** The first place of `block` a caret can stand at: the start of its first text a caret can
 *  enter, or the block itself where it holds none. An atom's text and a collaborator's cursor
 *  label sit in `contenteditable="false"`, where a caret cannot go. The walk stops at that text. */
function firstPlace(block: HTMLElement): Point {
  const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node.parentElement?.isContentEditable === true) return [node, 0];
  }
  return [block, 0];
}

/** `at.offset` characters into the editable text of `block`, where each hard break is one "\n"
 *  in the place it stands (`isHardBreak`), and so is the start of each paragraph after the first,
 *  as `pressInWords` counts them, for the count and for the word pressed: into the next text,
 *  where one ends there, for a press whose `after` is `"text"`; right after a hard break, in its
 *  parent, or at the start of a paragraph, where the count lands right after its "\n"; at the end
 *  of the paragraph before, where the count lands right before a paragraph's "\n"
 *  (`beforeParagraph`); or, where the count runs past the block's text, the block's end (below).
 *  A press whose `after` is `"atoms"` goes on past the atoms that follow that place
 *  (`afterAtoms`). Where the text there is not the word
 *  pressed between its neighbours, it goes as far into the nearest place that is, if one is. A
 *  count past the end of the block's text - a press on words the row draws outside the block,
 *  as a decision's row draws the section under its heading - searches for no word, and lands at
 *  the block's end, the place in it nearest the press: its last editable place, and past the
 *  atoms that end the block (`afterAtoms`), so a letter typed there goes after them. A
 *  count of 0 for a press with no `after` lands at the start of the block's first paragraph where
 *  atoms open it, before them, as a press inside the first of them counts: the count holds no
 *  atom, so the first thing it counts - a text, a hard break - stands after them, and a paragraph
 *  of atoms alone holds nothing counted. */
function placeAt(block: HTMLElement, at: CaretAt): Point {
  const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
  // The editor's text in `block`, in order: each text a caret can enter, each hard break, and
  // each paragraph after the first, whose start ends the line the paragraph before it ends.
  const held: (Text | Element)[] = [];
  // The block's first paragraph, whose start ends no line; the block itself until one is met.
  let first: Element = block;
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node.parentElement?.isContentEditable !== true) continue;
    if (node instanceof Text || isHardBreak(node)) held.push(node);
    else if (node instanceof Element && node.localName === "p") {
      if (first === block) first = node;
      else held.push(node);
    }
  }
  const [before, word, following, into] = at.word ?? ["", "", "", 0];
  const text = held.map((node) => (node instanceof Text ? node.data : "\n")).join("");
  const start = at.offset - into - before.length;
  const pressed = before + word + following;
  const later = text.indexOf(pressed, start);
  const earlier = text.lastIndexOf(pressed, start);
  const found =
    at.offset > text.length
      ? -1
      : later < 0 || (earlier >= 0 && start - earlier < later - start)
        ? earlier
        : later;
  let remaining = Math.max(0, found < 0 ? at.offset : found + before.length + into);
  // A count of 0 stands before the atoms that open the block's first paragraph, where any do:
  // `afterAtoms` moves on from that paragraph's start only past an atom.
  if (remaining === 0 && at.after === undefined) {
    const opening: Point = [first, 0];
    if (afterAtoms(block, opening) !== opening) return opening;
  }
  let place: Point | undefined;
  for (const [index, node] of held.entries()) {
    const size = node instanceof Text ? node.data.length : 1;
    if (remaining < size + (at.after === "text" ? 0 : 1)) {
      if (node instanceof Text) place = [node, remaining];
      else if (node.localName === "p") {
        place = remaining === 0 ? beforeParagraph(held[index - 1] ?? first) : [node, 0];
      } else {
        const beside = document.createRange();
        if (remaining === 0) beside.setStartBefore(node);
        else beside.setStartAfter(node);
        place = [beside.startContainer, beside.startOffset];
      }
      break;
    }
    remaining -= size;
  }
  place ??= afterAtoms(block, lastPlace(block));
  return at.after === "atoms" ? afterAtoms(block, place) : place;
}

/** Where `placeAt`'s count lands right before the "\n" of a paragraph's start: at the end of the
 *  paragraph before, right after `previous`, the last thing counted before that "\n" - at the end
 *  of a text, or right after a hard break, in its parent - or, where `previous` is the paragraph
 *  before itself, which holds nothing counted, at its start. */
function beforeParagraph(previous: Text | Element): Point {
  if (previous instanceof Text) return [previous, previous.data.length];
  if (!isHardBreak(previous)) return [previous, 0];
  const beside = document.createRange();
  beside.setStartAfter(previous);
  return [beside.startContainer, beside.startOffset];
}

/** Whether `node`, a child of the editor's editable text, is a hard break: Milkdown draws one as a
 *  `br` (`@milkdown/preset-commonmark`'s `hardbreakSchema`). The `br.ProseMirror-trailingBreak`
 *  ProseMirror draws at the end of a paragraph, so its last line keeps its height, is none. */
function isHardBreak(node: Node): node is Element {
  return (
    node instanceof Element &&
    node.localName === "br" &&
    !node.classList.contains("ProseMirror-trailingBreak")
  );
}

/** The place right after the atoms - elements the caret cannot enter - that follow `place` in
 *  `block`, before whatever comes next: an element that holds nothing, as a hard break and the
 *  separator ProseMirror draws after an atom that ends a paragraph are, text, or the block's end;
 *  `place` itself where no atom follows it. `place` is where `placeAt` counts to: a place in a
 *  text, which only that text's end can have an atom after, a place beside a hard break, in its
 *  parent, the start of a paragraph, or the start of `block` where it holds no text
 *  (`lastPlace`). The walk goes on from the node right after `place`: the child at its offset,
 *  or, past its last child, the node after the one it is in. What an atom holds - its text, a
 *  picture - sits in `contenteditable="false"` and is passed with it, and an element the caret
 *  can enter that holds more, as a mark's does, is walked into. */
function afterAtoms(block: HTMLElement, place: Point): Point {
  const [from, offset] = place;
  if (from instanceof Text && offset < from.data.length) return place;
  const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
  let node: Node | null = from.childNodes[offset] ?? null;
  if (node !== null) walker.currentNode = node;
  else {
    walker.currentNode = from;
    node = walker.nextSibling();
    while (node === null && walker.parentNode() !== null) node = walker.nextSibling();
  }
  let after = place;
  for (; node !== null; node = walker.nextNode()) {
    if (node.parentElement?.isContentEditable !== true) continue;
    if (node instanceof HTMLElement && !node.isContentEditable) {
      const range = document.createRange();
      range.setStartAfter(node);
      after = [range.startContainer, range.startOffset];
    } else if (node.firstChild === null) return after;
  }
  return after;
}

/** The last place of `block` a caret can stand at: the end of its last text a caret can enter,
 *  or the block itself where it holds none (`firstPlace`). */
function lastPlace(block: HTMLElement): Point {
  const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
  let last: Node | null = null;
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node.parentElement?.isContentEditable === true) last = node;
  }
  return last === null ? [block, 0] : [last, last.textContent?.length ?? 0];
}
