import type { CaretAt } from "../caret-place";
import { drawsBlock, EDITOR_BOX_ATTRIBUTE } from "../node-caret";
import { FOCUSABLE } from "../RowText";
import { ROW_WRITTEN } from "../row-references";

/** The item containing the focus, if it belongs to this tree. */
export function focusedTreeItem(tree: HTMLElement): HTMLElement | null {
  const item = document.activeElement?.closest<HTMLElement>('[role="treeitem"]') ?? null;
  return tree.contains(item) ? item : null;
}

/** What a press on a row's words is not: a link, a control or a chip, where the press is theirs. */
const NO_WORDS = `${FOCUSABLE}, summary, [role="button"], [role="link"], [data-node-trail]`;

/** A code block and a table, which scroll sideways in a row's words and take a tab stop for the
 *  keys that scroll them (`RowText.tsx`'s `useOutOfTabOrder`): their words are the row's text. */
const SCROLLER = "pre, table";

/** Which words a press hit of a row `rows` selects - a statement or a kept row of the Spec view
 *  (`SpecFilterBody.tsx`), a row of the outline that takes a caret (`useNodeEditing.ts`) -
 *  excluding their links, controls and chips. A code block or a table in them is their words,
 *  though it takes a tab stop (`SCROLLER`). */
export function rowWordsAt(target: EventTarget | null, rows: string): HTMLElement | null {
  if (!(target instanceof Element)) return null;
  const words = target.closest<HTMLElement>("[data-node-words]");
  if (words?.parentElement?.closest(rows) == null) return null;
  let control = target.closest(NO_WORDS);
  while (control?.matches(SCROLLER) === true) {
    control = control.parentElement?.closest(NO_WORDS) ?? null;
  }
  return words !== null && !words.contains(control) ? words : null;
}

/** The press a click reads on `words` (`pressInWords`) where it puts the caret in `row`: `words`
 *  are what the press's `mousedown` hit (`rowWordsAt`), and the click is a press, as a key's is
 *  not, on the same words of a row `rows` selects, that selected nothing - a drag that selects
 *  words opens no editor, and the selection stays - on `row`, which has a key other than
 *  `editingRow`, the row edited, and which holds the focus the press gave: the row itself, or a
 *  code block or a table of its words, which takes the focus of a press on it. None where any of
 *  that fails. */
export function wordsPressAt(
  event: MouseEvent,
  words: HTMLElement | null,
  rows: string,
  row: HTMLElement | null,
  editingRow: string | undefined
): CaretAt | undefined {
  const rowKey = row?.dataset.rowKey;
  if (
    event.detail > 0 &&
    words !== null &&
    words === rowWordsAt(event.target, rows) &&
    window.getSelection()?.isCollapsed !== false &&
    rowKey !== undefined &&
    rowKey !== editingRow &&
    row?.contains(document.activeElement) === true
  ) {
    return pressInWords(words, event.clientX, event.clientY);
  }
  return undefined;
}

/** How what else the commit draws beside a row's held words is styled while `holdDrawnWords`
 *  holds them: out of the row's flow, so it takes no room, and drawn nowhere. */
const HELD_ASIDE = {
  insetInline: "0",
  pointerEvents: "none",
  position: "absolute",
  top: "0",
  visibility: "hidden",
} as const;

/**
 * Keeps `row` drawn as it stands while the editor that opens in place of its words draws (R10):
 * until that editor draws `blockId`'s block (`drawsBlock`), or the row takes down the host it
 * drew for the editor, which ends the editing. The commit that opens a row's editing draws an
 * empty host for the editor's stage where the words were - in the words' own box, which the
 * outline's rows and a statement keep, or in its place (`NodeRow.tsx`, `SpecFilterBody.tsx`) -
 * and the editor draws in it from nothing once its room has answered. Unheld, the row draws its
 * words nowhere for 3 to 11 frames after a press, the rows under it rise and fall, and the page's
 * clamp and its scroll anchoring move the page. A press's focus comes with that commit as well -
 * the row takes it once the press is over - and an outline row draws its body, its acts and a
 * wider margin with the focus, which can narrow its words onto a second line.
 *
 * So what is held is the row's card where it draws one (`data-node-card`: the outline's rows and
 * the Plan view's steps), which all of that is drawn in, and else its words (the Spec view's
 * rows). A copy of it as it stands now goes in after it, which no key, press or assistive reader
 * reaches (`inert`), and the held element takes no room and is drawn unseen over the copy, which
 * takes its place, clipped to it, as the row's editor box (`EDITOR_BOX_ATTRIBUTE`), first of the
 * two where the page looks in the row: a press on the words the reader sees, or a Tab, lands in
 * the row's editor as it lands in an editor box that has drawn nothing yet, and keeps the editing
 * on (`useNodeEditing.ts`'s press rule). Where the commit takes the held words down and draws the
 * host in their place, the host is held so in turn; whatever else it draws beside held words - a
 * statement's chips, moved below them - takes no room and draws nothing. The hold lets go at the
 * mutation observer's turn that sees the node's block drawn, which comes before the editing's own
 * (`useNodeEditing.ts`'s `watch`, made after this observer, so told after it): the editing puts
 * the caret in and holds the editor's box at the press (`holdEditorAtBlock`) before the browser
 * draws that frame. Words that hold an editor already are no words to hold, and a row that draws
 * none keeps nothing.
 */
export function holdDrawnWords(row: Element | null | undefined, blockId: string | undefined): void {
  const words = row?.querySelector<HTMLElement>("[data-node-words]");
  const card = row?.querySelector<HTMLElement>("[data-node-card]") ?? words;
  const around = card?.parentElement;
  if (row == null || words == null || card == null || around == null) return;
  if (words.querySelector("[contenteditable]") !== null) return;
  // What is held: the card, or the words, or the host the commit draws in their place.
  let held = card;
  // What the words draw now, which the commit takes down, and what stands beside them.
  const drawn = words.firstChild;
  const beside = new Set(around.children);
  const copy = held.cloneNode(true) as HTMLElement;
  // An element's id is the row's own. The copy keeps the marks the page's styles draw the row's
  // card and words by, so it is drawn as they are, and stands after them, so the page finds them
  // first.
  for (const named of [copy, ...copy.querySelectorAll("[id]")]) named.removeAttribute("id");
  copy.inert = true;
  copy.setAttribute("aria-hidden", "true");
  held.after(copy);
  // Each element held, with the style it had before.
  const styles: (readonly [HTMLElement, string])[] = [];
  const hold = (element: HTMLElement, style: Partial<CSSStyleDeclaration>) => {
    styles.push([element, element.style.cssText]);
    Object.assign(element.style, style);
  };
  // Out of the flow first, so the copy stands where the element stood, and then over the copy.
  const over = (element: HTMLElement) => {
    hold(element, { opacity: "0", overflow: "hidden", position: "absolute" });
    Object.assign(element.style, {
      height: `${copy.offsetHeight}px`,
      left: `${copy.offsetLeft}px`,
      top: `${copy.offsetTop}px`,
      width: `${copy.offsetWidth}px`,
    });
    element.setAttribute(EDITOR_BOX_ATTRIBUTE, "");
  };
  over(held);
  // The host the editor draws in, once the commit has drawn it.
  let host: Element | null | undefined;
  const watch = new MutationObserver(() => {
    if (host === undefined) {
      if (words.isConnected && drawn !== null && words.contains(drawn)) return;
      const added = [...around.children].filter(
        (child): child is HTMLElement =>
          child instanceof HTMLElement && child !== copy && !beside.has(child)
      );
      if (!held.isConnected) {
        const next = added.shift();
        if (next === undefined) return;
        held = next;
        over(held);
      }
      host = words.isConnected ? words.firstElementChild : held;
      for (const element of added) hold(element, HELD_ASIDE);
    }
    if (host instanceof HTMLElement && host.isConnected && !drawsBlock(host, blockId)) return;
    watch.disconnect();
    copy.remove();
    for (const [element, style] of styles) {
      element.style.cssText = style;
      element.removeAttribute(EDITOR_BOX_ATTRIBUTE);
    }
  });
  watch.observe(row, { childList: true, subtree: true });
}

/**
 * Each element of a row's drawn words that carries `ROW_WRITTEN`, counted as the text its mark
 * holds: what the words draw in place of the text the editor holds (`row-references.ts`).
 *
 * Every other text counts as drawn: a hard break is a `br` in both and a paragraph a `p`, and each
 * reading counts a hard break and the start of each paragraph after the first as one character,
 * "\n", which neither holds as text (`caret-place.ts`'s `placeAt`); and what the editor draws as a
 * widget - a reference's title, a collaborator's cursor - stands outside its editable text and is
 * not drawn by the view. A mark with no text is an atom: a press inside it counts as at its start,
 * and a press past it goes after it.
 */
const HELD_OTHERWISE = `[${ROW_WRITTEN}]`;

/** Whether `element`, one of `HELD_OTHERWISE`, stands for an atom of the editor's: its mark holds
 *  no text of the editor's. */
function isAtom(element: Element): boolean {
  return element.getAttribute(ROW_WRITTEN) === "";
}

/** The blocks of a row's words whose end ends the line a press stands on (`pressInWords`): a
 *  paragraph and a heading, which hold text and atoms alone. */
const TEXTBLOCK = "p, h1, h2, h3, h4, h5, h6";

/** What a row's words draw that its editor holds no text of: the chips that trail the words, and
 *  what a drawn diagram adds beside its source, the summary of the disclosure that holds it and
 *  the line that says why a diagram failed (`refs/mermaid-diagrams.ts`'s `drawBlock`). The editor
 *  draws its own summary and status line `contenteditable="false"`, which `placeAt` passes. */
const DRAWN_BESIDE =
  '[data-node-trail], .dispatch-mermaid-source > summary, .dispatch-mermaid > [role="status"]';

/**
 * Reads the press before the editor replaces the words, as the count of the editor's characters
 * before it: its text, and each hard break and the start of each paragraph after the first as one
 * "\n", not markup or the lines a wrap makes, so a different wrap in the editor does not change
 * the caret's place. What the view draws in place of the editor's text counts as the editor holds
 * it (`HELD_OTHERWISE`), and a press inside one counts as at its start. With the count it reads
 * the word pressed, from the words read the same way, for the editor to find where the count
 * lands in another word (`pressedWord`).
 *
 * An atom holds no text, so the count at the start of the text after one is also the end of the
 * text before it, or the words' start where the atom opens them. A press at the start of a drawn
 * text with anything counted before it - text, a hard break, the start of a paragraph after the
 * first, or an atom, which counts as no character - says so (`after: "text"`), and the editor
 * puts the caret in that text, where the press was: after the atom, on the line after a hard
 * break, or in the paragraph after another. A hard break's "\n" keeps the count after the break
 * from the count before it, and so does a paragraph's: a row's block can hold more than one
 * paragraph, and the end of each ends its last line as a hard break ends a line. A hard break, or
 * the start of a paragraph after the first, at or after the press's place, met before that place
 * is counted, ends the line the press was on: the count is the end of that line, before the "\n",
 * with no `after: "text"`, and the editor puts the caret there, before the break or at the end of
 * the paragraph before. A place inside a hard break stands at the break, and a place at a
 * paragraph's first place stands in that paragraph, after its start. The end of the place's
 * textblock - a paragraph or a heading (`TEXTBLOCK`) - ends its line whatever block follows it, a
 * code block, a heading or a paragraph: a press there goes into no text after it, and past at most
 * the atoms that textblock ends with.
 * Where an atom is the last thing counted before a press there, or before a press past everything
 * counted, the press says it fell past that atom (`after: "atoms"`), and the editor puts the
 * caret after the atom, on its line, rather than before it; a press inside the atom still counts
 * as at its start. The browser can answer a point past the end of the line a marked element ends
 * with a place inside it - Chromium answers the end of its text - so a place inside one reads as
 * right after it where the point stands past the end of its last line (`pastAtomEnd`): after an
 * atom, and after a reference's words as the editor holds them. An atom drawn with no text - a
 * picture once it has loaded - counts as one too, so the walk reads each element drawn in place of
 * the editor's text before its own texts. The browser answers a point past the end of a line whose
 * last text ends with a space with a place in that text before the space, which the line's end
 * collapses - Chromium does - and so before what follows that text on the line, where nothing
 * there draws a box: a picture whose reference names no artifact is drawn as a link with no words.
 * Where a line ends with an atom or a reference and then such a picture, the place right after the
 * atom or the reference that a place inside it reads as stands before the picture too. So a place
 * in a text outside every marked element, with only spaces after it in that text, or a place right
 * after an element - one the browser answered, or the one a place inside a marked element reads
 * as - with nothing after it before a hard break, the end of its textblock or the words' end but
 * texts of spaces alone and elements that draw no box, stands at the end of that line
 * (`toLineEnd`): the count goes past all of it, the spaces as the text they are and an atom among
 * those elements as the last thing counted, so the press says it fell past that atom. A place with
 * an element drawn in a box or a character that is no space after it stays where it is. Only such
 * a place reads the boxes of the elements after it, and only of those in its textblock, so no
 * other press lays the words out. A text with no characters - the link pass leaves one where a
 * reference starts or ends a text (`row-references.ts`'s `linkRowReferences`) - holds nothing to
 * press or count, so the walk passes it: no drawn text begins there, and an atom before it is
 * still the last thing counted. The walk passes too what the row draws that the editor holds no
 * text of (`DRAWN_BESIDE`): the chips that trail the words, and what a drawn diagram adds beside
 * its source.
 */
export function pressInWords(words: HTMLElement, x: number, y: number): CaretAt {
  const doc = words.ownerDocument;
  const position = doc.caretPositionFromPoint?.(x, y);
  const range = position == null ? doc.caretRangeFromPoint?.(x, y) : undefined;
  const node = position?.offsetNode ?? range?.startContainer;
  if (node === undefined || !words.contains(node)) return { x, y, offset: 0 };
  const end = doc.createRange();
  end.setStart(node, position?.offset ?? range?.startOffset ?? 0);
  const marked = (node instanceof Element ? node : node.parentElement)?.closest(HELD_OTHERWISE);
  if (marked == null) toLineEnd(words, end);
  else if (pastAtomEnd(marked, x, y)) {
    end.setStartAfter(marked);
    toLineEnd(words, end);
  }
  // The textblock the place stands in: its end ends the line the press was on, whatever block
  // comes after it.
  const container = end.startContainer;
  const line = (container instanceof Element ? container : container.parentElement)?.closest(
    TEXTBLOCK
  );
  const walker = doc.createTreeWalker(words, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
  // The words as the editor holds them, and the press's place in them once it is passed.
  let held = "";
  let offset: number | undefined;
  // "text" where that place is the start of a drawn text with anything counted before it, and
  // "atoms" where it is past an atom, with no text counted after it.
  let after: CaretAt["after"];
  // The element drawn in place of the editor's text the last thing counted belongs to, whose
  // texts count nothing more.
  let counted: Element | null = null;
  // Whether a paragraph has been met, so that the next one met is a paragraph after the first.
  let paragraphMet = false;
  for (let drawn = walker.nextNode(); drawn !== null; drawn = walker.nextNode()) {
    const element = drawn instanceof Element ? drawn : drawn.parentElement;
    if (element?.closest(DRAWN_BESIDE) != null) continue;
    // Every element but one of `HELD_OTHERWISE` is passed unread, but for a hard break and the
    // start of a paragraph after the first, each counted as the doc above says.
    if (drawn instanceof Element && !drawn.matches(HELD_OTHERWISE)) {
      const paragraph = drawn.localName === "p";
      const opens = paragraph && paragraphMet;
      if (paragraph) paragraphMet = true;
      if (opens || drawn.localName === "br") {
        if (offset === undefined && end.comparePoint(drawn, 0) >= (opens ? 1 : 0)) {
          offset = held.length;
          if (counted !== null && isAtom(counted)) after = "atoms";
        }
        counted = null;
        held += "\n";
      }
      continue;
    }
    // A text with no characters holds nothing to press or count.
    if (drawn instanceof Text && drawn.data === "") continue;
    const other = element?.closest(HELD_OTHERWISE) ?? null;
    if (other !== null && other === counted) continue;
    if (offset === undefined) {
      if (other?.contains(end.startContainer) === true || end.comparePoint(drawn, 0) >= 0) {
        offset = held.length;
        // What comes after the end of the place's textblock is on no line the press was on, so
        // the press goes past at most the atoms it ends with. An atom counts as no character, so
        // after one that opens the words `held` is still empty, and `counted` is that atom.
        if (line != null && !line.contains(drawn)) {
          if (counted !== null && isAtom(counted)) after = "atoms";
        } else if (other === null && (held !== "" || counted !== null)) after = "text";
      } else if (drawn === end.startContainer) offset = held.length + end.startOffset;
    }
    counted = other;
    held += (other === null ? drawn.textContent : other.getAttribute(ROW_WRITTEN)) ?? "";
  }
  // A press past everything counted, after an atom - an element drawn in place of no text of the
  // editor's, as a reference is not - goes after that atom.
  if (offset === undefined && counted !== null && isAtom(counted)) after = "atoms";
  const at = offset ?? held.length;
  return {
    x,
    y,
    offset: at,
    word: pressedWord(held, at),
    after,
  };
}

/** Whether the point (`x`, `y`) stands past the end of the last line of `marked`, an element drawn
 *  in place of the editor's text (`HELD_OTHERWISE`) - an atom or a reference: right of its last
 *  box. The last box is the rightmost of that line: the page draws every row left to right -
 *  nothing in it sets `dir` or `direction` - and Chromium gives the boxes of one line left to right
 *  on the screen. A box is on the last line where its middle stands at or below the last box's
 *  top; a padded element's boxes can be taller than its line and overlap the line above, as a link
 *  under `.prose` is, so no edge tells the two lines apart. An atom's box is as tall as its font,
 *  not as its line, so `y` only tells the last line from the one before it, the last box above the
 *  last line: the two lines meet half way between that box's foot and the last box's top, and a
 *  point at or above that is on no last line. An element whose boxes all stand on one line has no
 *  line before its last. Read only for a place the browser answered inside such an element, so no
 *  other press lays the words out. */
function pastAtomEnd(marked: Element, x: number, y: number): boolean {
  const boxes = marked.getClientRects();
  const last = boxes[boxes.length - 1];
  if (last === undefined) return false;
  let earlier: DOMRect | undefined;
  for (const box of boxes) {
    if (box.top + box.bottom < 2 * last.top) earlier = box;
  }
  if (earlier !== undefined && y <= (earlier.bottom + last.top) / 2) return false;
  return x > last.right;
}

/** A character that is no space a line's end collapses: the view draws its words with CSS's
 *  collapsible white space, spaces, tabs and line feeds. */
const NO_SPACE = /[^ \t\n]/u;

/** Moves `end` to the end of the line it stands at the end of, where it is such a place
 *  (`pressInWords`). `end` is the place the browser answered in `words` outside every element
 *  drawn in place of the editor's text, or the place right after such an element that a place the
 *  browser answered inside it reads as (`pastAtomEnd`). Such a place is a place in a text with only
 *  spaces after it in that text, or a place right after an element, with nothing after it before a
 *  hard break, the end of the place's textblock or the words' end but texts of spaces alone and
 *  elements that draw no box, every client rect of no width or none; from a place right after an
 *  element, the walk starts after what that element holds. The line ends right before that hard
 *  break, at the end of that textblock - the paragraph or the heading the place stands in
 *  (`TEXTBLOCK`) - where the words go on after it, or at the words' end; the chips that trail the
 *  words (`data-node-trail`) stand after their end. The walk lays out each element after the
 *  place, in its textblock, until one draws a box, the elements inside one that draws none among
 *  them, since what an element holds can draw boxes of its own. Anything else leaves `end` as it
 *  is. */
function toLineEnd(words: HTMLElement, end: Range): void {
  const at = end.startContainer;
  // The node the walk starts after: the place's text, or the last node of the element right
  // before the place, so the walk passes what that element holds.
  let last: Node;
  if (at instanceof Text) {
    if (NO_SPACE.test(at.data.slice(end.startOffset))) return;
    last = at;
  } else {
    const element = at.childNodes[end.startOffset - 1];
    if (!(element instanceof Element)) return;
    last = element;
    while (last.lastChild !== null) last = last.lastChild;
  }
  const paragraph = (at instanceof Element ? at : at.parentElement)?.closest(TEXTBLOCK) ?? null;
  const walker = words.ownerDocument.createTreeWalker(
    words,
    NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT
  );
  walker.currentNode = last;
  for (let after = walker.nextNode(); after !== null; after = walker.nextNode()) {
    if (paragraph !== null && !paragraph.contains(after)) {
      end.setStart(paragraph, paragraph.childNodes.length);
      return;
    }
    if (after instanceof Text) {
      if (NO_SPACE.test(after.data)) return;
    } else if (after instanceof Element) {
      if (after.localName === "br") {
        end.setStartBefore(after);
        return;
      }
      if (after.closest("[data-node-trail]") !== null) break;
      for (const box of after.getClientRects()) if (box.width > 0) return;
    }
  }
  end.setStart(words, words.childNodes.length);
}

/** The word at `offset` in `text` - the run of characters that are no space around it - with
 *  the text from the start of the word before it and the text to the end of the word after it,
 *  and how far into the word `offset` is (`CaretAt`); none where `offset` stands in no word. */
function pressedWord(text: string, offset: number): CaretAt["word"] {
  // Where the run of spaces, or of characters that are no space, beside `from` ends: before it
  // where `step` is -1, after it where `step` is 1. One step a character, so a long run of
  // characters that are no space costs no more than its length.
  const across = (from: number, step: -1 | 1, space: boolean): number => {
    let at = from;
    for (;;) {
      const next = step < 0 ? at - 1 : at;
      if (next < 0 || next >= text.length || /\s/.test(text.charAt(next)) !== space) return at;
      at += step;
    }
  };
  const start = across(offset, -1, false);
  const end = across(offset, 1, false);
  if (start === end) return undefined;
  const before = text.slice(across(across(start, -1, true), -1, false), start);
  const following = text.slice(end, across(across(end, 1, true), 1, false));
  return [before, text.slice(start, end), following, offset - start];
}
