import { type RefObject, useLayoutEffect, useMemo, useRef, useState } from "react";

import { type AgentText, useAgentText } from "../refs/AgentName";
import { type KnownReferences, useKnownReferences } from "../refs/reference-names";
import { cutMayEndAfter, drawnLine, firstLineOf, TRAILING_MARKS } from "./first-line";
import { usePaneShown, whileShown } from "./pane-shown";
import { withoutDirectiveLines } from "./RowText";
import {
  knownIssueKeys,
  plainReferenceWords,
  rowReferenceNames,
  rowReferences,
} from "./row-references";

/**
 * What the Contents pane reads once for every entry it draws on one line (R1, R14): how wide its
 * list is, and what an entry needs to say how wide its own words are drawn. The outline's rows
 * draw their words whole; an entry of the list is one of the places the page draws one line for
 * a node.
 *
 * An entry cuts its node's first line at a word to the room its own box leaves it, and no entry
 * may read its own layout to learn that room: that is a layout read per entry, and again on
 * every resize. So the list reads one width - its own, which is every entry's before its indent
 * - with one `ResizeObserver` (`useOneLineBox`), and each entry sums its own parts against it:
 * the parts its classes size in pixels, and its words, measured on a canvas in the face the
 * list sets them in, which lays out nothing on the page.
 */
export interface OneLineBox {
  /** The face the tree's words are set in, as the tree's computed `font-family`. */
  readonly family: string;
  /** How many CSS pixels one `rem` is, which every part of a row its classes size is in. */
  readonly rem: number;
  /** The tree's own width, in CSS pixels. */
  readonly width: number;
  /** How wide `text` is drawn at `size` rem in the tree's face, at `weight` where it is not the
   *  face's regular one, in CSS pixels. */
  readonly widthOf: (text: string, size: number, weight?: number) => number;
}

/** The offscreen canvas every list measures its words on, made when the first list asks, and
 *  the context it last gave with the font that context was last set to. A list made one canvas
 *  of its own each time it mounted, for every list of every page; they measure in turns and
 *  never at once, so one serves them all, and the font is tracked here, beside the context
 *  that holds it, and not per box: two boxes in different faces share the context, and each
 *  measures in its own face by setting it whenever it is not the one the context holds. A
 *  canvas gives its one context on every ask, so the context is the same for every list. */
let measuringCanvas: HTMLCanvasElement | undefined;
let measuring: { readonly context: CanvasRenderingContext2D; font: string } | undefined;

/** The context every list measures on, and the font it holds: none where the page has no canvas
 *  to measure on. */
function sharedCanvasContext(): NonNullable<typeof measuring> | null {
  measuringCanvas ??= document.createElement("canvas");
  const context = measuringCanvas.getContext("2d");
  if (context === null) return null;
  if (measuring?.context !== context) measuring = { context, font: "" };
  return measuring;
}

/**
 * The list's one reading of its own width, for its one-line entries: taken as the list is first
 * laid out, before it is painted, again whenever its box changes size, by one `ResizeObserver`
 * on the list and none on any entry, and again whenever the document's fonts finish loading. A
 * reading that says what it said before leaves the entries alone. Undefined where the page has
 * no canvas to measure words on, which is no browser this page runs in; an entry given none
 * draws its first line uncut.
 *
 * The fonts are read because `styles.css` loads Inter with `font-display: swap`: the list's
 * first frames are drawn in the fallback while Inter's file is on its way, and drawn again in
 * Inter once it arrives, and neither the family the list names nor its width changes then. An
 * entry cut in the first face would keep that cut: where that face is wider it leaves out a
 * word its box has room for, and where it is narrower its line runs past its box. So each
 * `loadingdone` - a face the document was loading has arrived, or failed - makes a new reading
 * whatever the width, and each entry measures its words again in the face that now draws them.
 *
 * In a Contents pane hidden under a view that draws none (`PaneShown`), it watches neither the
 * box nor the fonts, and the hide itself draws nothing again. Shown again, it reads the box again
 * (`whileShown`), and reads it as a `loadingdone` would where a face settled meanwhile
 * (`settledFaces`), which no listener heard.
 */
export function useOneLineBox(tree: RefObject<HTMLElement | null>): OneLineBox | undefined {
  const [box, setBox] = useState<OneLineBox | undefined>(undefined);
  const pane = usePaneShown();
  // The faces settled as the watch last stopped, undefined before its first.
  const facesAtStop = useRef<number | undefined>(undefined);
  useLayoutEffect(() => {
    const element = tree.current;
    if (element === null) return;
    const shared = sharedCanvasContext();
    if (shared === null) return;
    return whileShown(pane, () => {
      let width = element.getBoundingClientRect().width;
      // `faces`: the document's fonts changed, so the same family and width draw other widths.
      const read = (faces: boolean) => {
        // A face that finished loading is set anew: the context's own font string is the same
        // one, and the entries measure in the face that now draws it.
        if (faces) shared.font = "";
        const family = window.getComputedStyle(element).fontFamily;
        const rem = Number.parseFloat(window.getComputedStyle(document.documentElement).fontSize);
        if (!(width > 0 && rem > 0)) return;
        setBox((held) => {
          if (!faces && held?.width === width && held.rem === rem && held.family === family) {
            return held;
          }
          return {
            family,
            rem,
            width,
            widthOf: (text, size, weight) => {
              const font = `${weight === undefined ? "" : `${weight} `}${size * rem}px ${family}`;
              // Setting a canvas's font parses it, so a run of words in one font sets it once.
              if (font !== shared.font) {
                shared.context.font = font;
                shared.font = font;
              }
              return shared.context.measureText(text).width;
            },
          };
        });
      };
      const fonts = "fonts" in document ? document.fonts : undefined;
      read(facesAtStop.current !== undefined && facesAtStop.current !== settledFaces(fonts));
      const loaded = () => read(true);
      fonts?.addEventListener("loadingdone", loaded);
      const observer =
        typeof ResizeObserver === "undefined"
          ? undefined
          : new ResizeObserver((entries) => {
              const entry = entries[entries.length - 1];
              if (entry === undefined) return;
              width = entry.contentRect.width;
              read(false);
            });
      observer?.observe(element);
      return () => {
        fonts?.removeEventListener("loadingdone", loaded);
        observer?.disconnect();
        facesAtStop.current = settledFaces(fonts);
      };
    });
  }, [pane, tree]);
  return box;
}

/** How many of the document's faces have finished loading or failed: what a `loadingdone`
 *  follows, as each face goes from unloaded through loading to one of the two. */
function settledFaces(fonts: FontFaceSet | undefined): number {
  let settled = 0;
  for (const face of fonts ?? []) {
    if (face.status === "loaded" || face.status === "error") settled += 1;
  }
  return settled;
}

/** What a one-line entry draws of its node's first line. */
export interface OneLineCut {
  /** Whether the node's text carries on past `line`, which the entry draws its ellipsis for
   *  where the line ends inside a sentence (`drawnLine`). */
  readonly cut: boolean;
  readonly line: string;
  /** Whether `line` ends at its sentence's end (`firstLineOf`'s `sentence`), after which the
   *  entry draws no ellipsis (`drawnLine`); a line cut inside it ends at none. */
  readonly sentence: boolean;
}

/** How far a sum of a row's parts may be from the browser's own layout of them, in pixels: each
 *  box is laid out to a fraction of a pixel the canvas does not round to. */
const ROUNDING = 1;

/** The ends of a line's words as Unicode's word boundaries give them (UAX #29), and the ends of
 *  its characters as a reader sees them (its grapheme clusters). */
const WORD_SEGMENTS = new Intl.Segmenter(undefined, { granularity: "word" });
const CHARACTER_SEGMENTS = new Intl.Segmenter(undefined, { granularity: "grapheme" });

/** Whether `line` may be cut at `at`: nowhere inside a reference's stood-in word, a run of one
 *  private-use token (`referenceStandIns`), whose drawn word stands whole or not at all. */
function cutsNoToken(line: string, at: number): boolean {
  const before = line.charCodeAt(at - 1);
  return before < STAND_IN || before > STAND_IN + STAND_INS - 1 || line.charCodeAt(at) !== before;
}

/** Where `line` may be cut short of its end, in order: after each of its segments by `segments`
 *  that a cut may end after (`cutMayEndAfter`: no white space, and no mark the cut drops), and
 *  inside no token. A name's word is a token here, and the marks it ends with stand after it as
 *  written (`referenceStandIns`), so the cut drops them too. */
function cutsOf(line: string, segments: Intl.Segmenter): number[] {
  const ends: number[] = [];
  for (const { index, segment } of segments.segment(line)) {
    const end = index + segment.length;
    if (end < line.length && cutMayEndAfter(line, index, segment) && cutsNoToken(line, end)) {
      ends.push(end);
    }
  }
  return ends;
}

/**
 * The node's first line as a one-line entry draws it: `firstLineOf`'s line, cut again to the
 * pixels the entry's own box leaves it, so the entry is one line at every width (R1, design part
 * 3.2, the architect's ruling 4). The line is the longest run of it, measured as it is drawn
 * (`drawnLine`: with its ellipsis where the text carries on past a line that ends inside a
 * sentence), that ends at a word end as `Intl.Segmenter`'s word granularity gives them (UAX #29)
 * and fits beside the entry's other parts: "theorem-labs/agent-infra#4693 adds" cuts between its
 * words, "theorem-labs/agent-…". Where no word end falls inside that room, it is cut at the
 * room's end, at a character a reader sees as one, with its ellipsis: a further difference from
 * root R6's "cut at a word". The caller keeps the whole first line in the entry's accessible
 * name.
 *
 * `widthOf` is how wide a run of the line is drawn; `before` and `after` are the pixels the
 * entry's other parts take on either side of the line, the gaps to it included; `room` is the
 * width the entry's parts share.
 */
export function oneLineCut({
  after,
  before,
  room,
  text,
  widthOf,
}: {
  after: number;
  before: number;
  room: number;
  text: string;
  widthOf: (text: string) => number;
}): OneLineCut {
  const first = firstLineOf(text);
  if (first.line === "") return first;
  const budget = room - before - after - ROUNDING;
  // The whole line is read on its own first, since it carries no ellipsis where the text ends
  // with it or it is a whole sentence.
  if (widthOf(drawnLine(first)) <= budget) return first;
  // The longest run that ends at one of `ends` and fits `budget`, with its ellipsis. A longer run
  // is never narrower than a shorter one, so the ends are searched by halves.
  const fitting = (ends: readonly number[]): number | undefined => {
    let found: number | undefined;
    let low = 0;
    let high = ends.length - 1;
    while (low <= high) {
      const middle = Math.floor((low + high) / 2);
      const end = ends[middle] ?? 0;
      if (
        widthOf(drawnLine({ cut: true, line: first.line.slice(0, end), sentence: false })) <= budget
      ) {
        found = end;
        low = middle + 1;
      } else {
        high = middle - 1;
      }
    }
    return found;
  };
  const end =
    fitting(cutsOf(first.line, WORD_SEGMENTS)) ??
    fitting(cutsOf(first.line, CHARACTER_SEGMENTS)) ??
    0;
  return { cut: true, line: first.line.slice(0, end), sentence: false };
}

/** What a line that says a state draws (`statedLine`): its first line cut to the room it is left,
 *  how many of its parts stand, from the first (the rest gave way, and stand in its accessible
 *  name alone), and the least widths of its number's box and of each part's box, in pixels, where
 *  they were measured, so the lines of one list stand their first lines at one x. */
export interface StatedLine {
  readonly least?: { readonly lead: number; readonly parts: readonly number[] };
  readonly line: string;
  readonly parts: number;
}

/** One part of a line that says a state: its words, the words its box is at least as wide as
 *  (`least`, Spec's "No check", the widest state word), and whether it draws its shape before its
 *  words (`shape`). */
export interface StatedPart {
  readonly least?: string;
  readonly shape?: boolean;
  readonly words: string;
}

/** The ellipsis a line that says a state draws after the last of its parts drawn, where others
 *  gave way (`statedLineCut`). */
export const MORE_PARTS = "…";

/**
 * The room of a line that says a state - a Verification group's heading, and each index line of
 * Spec and Verification (the architect's rulings 2 and 3, design part 5) - where what says the
 * state stands before the first line: the number stands whole, then the parts (Spec's state word,
 * or Verification's counts in the header's order of states with "in child issues" after them),
 * each whole, and the first line takes the room that is left, cut as an entry's is
 * (`oneLineCut`), keeping at least a third of the line, or its whole width where that is
 * less. Where the parts do not fit beside that third, they give way one at a time from the end,
 * so "in child issues" goes first and "failed" last, and `MORE_PARTS` after the last part drawn
 * says that more stand in the line's accessible name.
 *
 * `before` is the pixels the line spends besides its parts and its words (its shape and its
 * number, each with its gap), `parts` the pixels each part takes with what parts it from the one
 * before, `more` the pixels `MORE_PARTS` takes, `room` the width its parts and its words share, and
 * `whole` the width of the box the line stands in, the sides it spends included: the first line
 * keeps a third of that, as the line is drawn. A third of `room` alone left it 105.8 px of an
 * index line 332 px wide, 31.9 %, its 20 px of padding not counted.
 */
export function statedLineCut({
  before,
  more,
  parts,
  room,
  text,
  whole = room,
  widthOf,
}: {
  before: number;
  more: number;
  parts: readonly number[];
  room: number;
  text: string;
  whole?: number;
  widthOf: (text: string) => number;
}): { readonly cut: OneLineCut; readonly parts: number } {
  const kept = Math.min(whole / 3, widthOf(drawnLine(firstLineOf(text))));
  const after = (drawn: number) =>
    parts.slice(0, drawn).reduce((sum, part) => sum + part, 0) + (drawn < parts.length ? more : 0);
  let drawn = parts.length;
  while (drawn > 0 && before + after(drawn) + kept > room - ROUNDING) drawn -= 1;
  return { cut: oneLineCut({ after: after(drawn), before, room, text, widthOf }), parts: drawn };
}

/** A text's words with each reference it cites unnamed while a line is cut from them, and the
 *  names put in after the cut (`referenceStandIns`). */
export interface ReferenceStandIns {
  /** A line cut from words `standIn` gave, with each reference in it named and each private-use
   *  character its author wrote drawn as written. */
  readonly named: (line: string) => string;
  /** `text` as the words a line is cut from: its typed blocks' source lines left out, each word
   *  of each reference's name and each private-use character it holds stood in for by its
   *  token. */
  readonly standIn: (text: string) => string;
}

/** The first character a token is made of: the Basic Multilingual Plane's private-use
 *  characters, U+E000 to U+F8FF, which are no space, letter, digit or mark. */
const STAND_IN = 0xe000;

/** How many tokens one holder makes, one private-use character each: one for each word of a
 *  reference's name it stands in for, and one for each private-use character its texts hold of
 *  their own. */
const STAND_INS = 0xf8ff - STAND_IN + 1;

/** One private-use character, which an author may write of their own: an icon pasted from a
 *  terminal or an icon font. */
const PRIVATE_USE = /[\ue000-\uf8ff]/gu;

/** One token in a line `named` is given: a run of one private-use character, with the ellipsis a
 *  cut drew right after it where that ellipsis ends the line. */
const TOKEN = /(([\ue000-\uf8ff])\2*)(…$)?/gu;

/** How a name's word ends that a line draws no ellipsis after: with an ellipsis of its own, after
 *  which `drawnLine` draws none. */
const NAME_END = /…$/u;

/** What a private-use character the author wrote is drawn as where its holder has no token left
 *  for it: U+FFFD, the replacement character. */
const NO_TOKEN = "\ufffd";

/**
 * What a plain line names the references it cites by (`referenceStandIns`), all of it what the
 * page already published from its one batched read (`useKnownReferences`), so a line asks the
 * server for nothing: the published names and the lines a chip names a block and a whole
 * document by, what the read answered of each post a line names by its citation, the posts read
 * as deleted and as edited, the references read as ambiguous, the keys an issue is named for,
 * which a line names where they stand bare (`knownIssueKeys`), how the page names an author
 * (`AgentText.author`), which a post's citation names its author and a deleted post's line its
 * actor by, and `issue`, the issue the line's record is on, by which a whole document is told
 * (`documentWord`). These are what the node's row in the outline names the same references by
 * (`RowText.tsx`'s `useRowNames`).
 */
export interface LineNames
  extends Pick<KnownReferences, "ambiguous" | "cited" | "deleted" | "edited" | "lines" | "names"> {
  readonly author: AgentText["author"];
  readonly issue: string | undefined;
  readonly issues: readonly string[];
}

/**
 * How the page draws a plain line that cites references: with every reference named in plain
 * words, and named only after the line is cut. A plain line is no link, so an address, a block id
 * or a fence drawn in it is one a reader can neither follow nor read: a typed block's source
 * lines are markup and no word of the text, so they are left out, and each reference the row's
 * reader finds (`rowReferences`: each address, and each bare key the page named an issue for,
 * and none the page read as ambiguous) is named by the same rule and from the same published
 * names as the node's row in the outline names it (`RowText.tsx`, `rowReferenceNames`,
 * `LineNames`), and written as plain text writes it (`plainReferenceWords`): an issue by its key
 * alone, with no status mark and no title, where the row draws its mark before the key; a block or
 * a whole document as its chip names it; a post by its citation, a deleted one's ending on its
 * deleted line; a post its author edited with its mark; and a reference the page published no
 * name for - a party, a target that is gone or has not answered - as the words its author wrote
 * (`RowReference.written`). So the words `standIn` is given hold each bare address as its author
 * wrote it (`lineWordsRaw`, and a person's quote's `firstBlockWordsRaw`), since one already named
 * leaves it nothing to name.
 *
 * `standIn` stands in for each word of a name by a token as long as the word: one private-use
 * character of its own, repeated, so a token holds no space, letter, digit or sentence mark,
 * with the name's own spaces between its tokens. Every cut is made on those words - a sentence
 * end, a leading label, `firstLineOf`'s limit, a row's width - and `named` puts each word in the
 * place of its token. So:
 *
 * - a name's own label ("R2. Every address…"), or any other mark inside a name, ends no
 *   sentence, where a cut made after the naming ended its author's sentence there;
 * - a name counts against `firstLineOf`'s 100 characters and a row's pixels as the characters
 *   the line draws of it, so the drawn line keeps to R1's limit;
 * - a cut never falls inside a word: it falls at a space, before a name, after it, or between
 *   two of its words, so a long name is cut at a word ("Read R2. Every address…") rather than
 *   dropped whole or carried past the limit whole. A limit that falls inside a token, which only
 *   a token run into the words before it with no space can make, draws the whole word;
 * - the marks a word of a name ends with (`TRAILING_MARKS`) stand after its token as written - a
 *   path's "theorem-labs/", a citation's "·" - so a cut reads them as the line draws them and
 *   ends before them, never after (`cutsOf`);
 * - a line draws one ellipsis, never two (below).
 *
 * One holder may stand in for the references of several texts whose lines are read together, as
 * a summary's runs are; past the 6,400 tokens the private-use characters make, a word is named
 * in its place, with each private-use character of it stood in for as the author's own are, so
 * `named` reads none of them as a token.
 *
 * A private-use character the author wrote is stood in for as a name's word is, by a token whose
 * name is that character, so `named` draws it as written and never as a reference's name. The
 * name is one character long, as the character is, so the line's length and its cuts are the
 * text's own. Every use of one character in the holder's texts takes the same token, and a run
 * of that token draws the character as many times as the run is long. Where the holder has no
 * token left for a character it has not met before, the character is drawn as U+FFFD, the
 * replacement character, since drawn as written it would be read as a token.
 *
 * A cut's ellipsis is decided on the line before the names go in (`drawnLine`), and a line cut
 * right after a name's word ends in its token, not in the word's own last character. So `named`
 * decides again, by `drawnLine`'s own rule, on an ellipsis that ends the line right after a
 * token: where the word ends with an ellipsis of its own ("R2. Every address…", which
 * `chipWords` cut), the line draws no second after it. A word that ends with a sentence's mark
 * keeps the cut's ellipsis, since a line cut inside its sentence draws one whatever its last
 * character. An ellipsis anywhere else stays as written.
 *
 * A line no cut is made in is `named(standIn(text))`.
 */
export function referenceStandIns({
  ambiguous,
  author,
  cited,
  deleted,
  edited,
  issue,
  issues,
  lines,
  names: published,
}: LineNames): ReferenceStandIns {
  const names: string[] = [];
  // The token each private-use character the author wrote is stood in for by, one per character.
  const owned = new Map<string, string>();
  // The holder's next token, one private-use character, which `named` draws as `name`.
  const tokenOf = (name: string): string => {
    const token = String.fromCharCode(STAND_IN + names.length);
    names.push(name);
    return token;
  };
  // `words` with each private-use character the author wrote stood in for by its token.
  const ownStandIns = (words: string): string =>
    words.replace(PRIVATE_USE, (character) => {
      let token = owned.get(character);
      if (token === undefined && names.length < STAND_INS) {
        token = tokenOf(character);
        owned.set(character, token);
      }
      return token ?? NO_TOKEN;
    });
  return {
    named: (line) =>
      names.length === 0
        ? line
        : line.replace(TOKEN, (whole: string, token: string, character: string, cut?: string) => {
            const name = names[character.charCodeAt(0) - STAND_IN];
            if (name === undefined) return whole;
            // A name's word's token stands in a line once, whole or cut inside it, and draws its
            // whole word once; an author's character's token is one character long, and a run
            // of it draws the character as many times as the run is long.
            const drawn = name.repeat(Math.ceil(token.length / name.length));
            return cut === undefined || NAME_END.test(name) ? drawn : `${drawn}${cut}`;
          }),
    standIn: (text) => {
      const words = withoutDirectiveLines(text);
      const found = rowReferences(words, issues, ambiguous);
      const known = rowReferenceNames(
        found,
        { cited, deleted, lines },
        (reference) => published.get(reference),
        issue,
        author
      );
      let held = "";
      let at = 0;
      for (const one of found) {
        // The author's words before the reference are stood in for first, so the holder's tokens
        // are taken in the order the text holds them.
        held += ownStandIns(words.slice(at, one.start));
        // Each word of the name a token as long as the word, with the name's own spaces between
        // them, so a cut falls between two of its words and inside none; the marks a word ends
        // with stand after its token as written, so no cut leaves them hanging.
        held += plainReferenceWords(one, { edited, names: known }, issue)
          .split(" ")
          .map((word) => {
            if (names.length >= STAND_INS) return ownStandIns(word);
            const marks = TRAILING_MARKS.exec(word)?.[0] ?? "";
            const stem = word.slice(0, word.length - marks.length);
            return `${stem === "" ? "" : tokenOf(stem).repeat(stem.length)}${marks}`;
          })
          .join(" ");
        at = one.end;
      }
      return `${held}${ownStandIns(words.slice(at))}`;
    },
  };
}

/** The pixels between two parts of a heading's one line, and the shape's width. */
const HEADING_GAP = 6;
const HEADING_MARK_WIDTH = 12;
/** The type of what a heading names and of the parts at its end, in `rem`: 14 and 12 px. */
const HEADING_WORDS_REM = 0.875;
const HEADING_PARTS_REM = 0.75;

/**
 * What a heading draws on its one line - the heading line under the view row
 * (`heading-line.tsx`) - of `words`, after its shape where it has one (`marked`) and its `lead` in
 * bold, with `parts` at the line's end in the type of counts: the whole first line with the parts
 * beside it where they fit (`after`), else the first line cut at a word to the whole width with
 * the parts given way, so the name is cut last (design part 5; Spec's heading line, S3). No
 * heading repeats the Filter's words, which stand in the view's header alone (the architect's
 * ruling 8). `padding` is the pixels the heading spends on its sides. Every reference is named as
 * the outline names it (`referenceStandIns`), but in the page's own words (`pageWords`). With no
 * box to measure in, the whole first line, the parts beside it.
 */
export function headingLineCut({
  box,
  lead,
  lineNames,
  marked,
  padding,
  pageWords,
  parts,
  words,
}: {
  box: OneLineBox | undefined;
  lead: string | undefined;
  lineNames: LineNames;
  marked: boolean;
  padding: number;
  pageWords: boolean;
  parts: readonly string[];
  words: string;
}): { readonly after: boolean; readonly line: string } {
  const references = referenceStandIns(lineNames);
  const text = pageWords ? words : references.standIn(words);
  const named = (line: string) => (pageWords ? line : references.named(line));
  const whole = drawnLine(firstLineOf(text));
  if (box === undefined) return { after: true, line: named(whole) };
  const before =
    (marked ? HEADING_MARK_WIDTH + HEADING_GAP : 0) +
    (lead === undefined ? 0 : box.widthOf(lead, HEADING_WORDS_REM, 600) + HEADING_GAP);
  const after = parts.reduce(
    (sum, part) => sum + HEADING_GAP + box.widthOf(part, HEADING_PARTS_REM, 500),
    0
  );
  const cutAt = (beside: number) =>
    oneLineCut({
      after: beside,
      before,
      room: box.width - padding,
      text,
      widthOf: (line) => box.widthOf(named(line), HEADING_WORDS_REM),
    });
  if (drawnLine(cutAt(after)) === whole) return { after: true, line: named(whole) };
  return { after: false, line: named(drawnLine(cutAt(0))) };
}

/** The pixels a part's shape takes with the gap after it: a 12 px shape and 4 px. */
const PART_SHAPE_WIDTH = 16;

/** The widest of `leads`, the numbers of one list, as `statedLine` draws a number: the one every
 *  number's box of the list is at least as wide as (its `leastLead`), so the list's parts and its
 *  first lines start at one x. Read by drawn width, not by length: the page's face draws its
 *  figures at widths of their own, so "44" is wider than "10", and the box of the first two-digit
 *  number left R20 to R44 standing 2 to 4 px right of R1 to R19. Undefined with no box to measure
 *  in, or no number. */
export function widestLead(
  box: OneLineBox | undefined,
  leads: readonly string[]
): string | undefined {
  if (box === undefined) return undefined;
  let widest: { readonly lead: string; readonly width: number } | undefined;
  for (const lead of leads) {
    const width = box.widthOf(lead, HEADING_WORDS_REM, 600);
    if (widest === undefined || width > widest.width) widest = { lead, width };
  }
  return widest?.lead;
}

/**
 * What a line that says a state draws (`statedLineCut`), measured in the list's or the column's
 * one box (`box`): a Verification group's heading, in place and under the view row, and each line
 * of a view's index. `lead`, the number, stands in bold after the shape where it has one
 * (`marked`), in a box at least as wide as `leastLead` (the list's widest number), so the lines
 * of one list stand their parts and their first lines at one x; `parts` stand in the type of
 * counts, each in a box at least as wide as its `least`, each parted from the one before by
 * `separator` where it is given (a heading's one run of counts, "2 failed · 7 no result"), and by
 * the gap alone where it is not (an index line's parts, each a box of its own); `words` are cut as
 * the line's first line, in bold where the line carries the current mark (`bold`). `padding` is
 * the pixels the line spends on its sides. Every reference is named as the outline names it
 * (`referenceStandIns`), but in the page's own words (`pageWords`). With no box to measure in,
 * the whole first line and every part.
 */
export function statedLine({
  bold = false,
  box,
  lead,
  leastLead,
  lineNames,
  marked = false,
  padding,
  pageWords,
  parts,
  separator,
  words,
}: {
  bold?: boolean;
  box: OneLineBox | undefined;
  lead: string | undefined;
  leastLead?: string;
  lineNames: LineNames;
  marked?: boolean;
  padding: number;
  pageWords: boolean;
  parts: readonly StatedPart[];
  separator?: string;
  words: string;
}): StatedLine {
  const references = referenceStandIns(lineNames);
  const text = pageWords ? words : references.standIn(words);
  const named = (line: string) => (pageWords ? line : references.named(line));
  if (box === undefined) {
    return { line: named(drawnLine(firstLineOf(text))), parts: parts.length };
  }
  const partWidth = (words: string) => box.widthOf(words, HEADING_PARTS_REM, 500);
  const leadWidth =
    lead === undefined
      ? 0
      : Math.max(
          box.widthOf(lead, HEADING_WORDS_REM, 600),
          leastLead === undefined ? 0 : box.widthOf(leastLead, HEADING_WORDS_REM, 600)
        );
  const least = parts.map(
    (part) =>
      (part.shape === true ? PART_SHAPE_WIDTH : 0) +
      Math.max(partWidth(part.words), part.least === undefined ? 0 : partWidth(part.least))
  );
  // Each part stands a gap from what is before it, or its separator after the part before; the
  // ellipsis stands as a part would after the last part drawn.
  const { cut, parts: drawn } = statedLineCut({
    before:
      (marked ? HEADING_MARK_WIDTH + HEADING_GAP : 0) +
      (lead === undefined ? 0 : leadWidth + HEADING_GAP),
    more:
      separator === undefined ? HEADING_GAP + partWidth(MORE_PARTS) : partWidth(` ${MORE_PARTS}`),
    parts: parts.map((part, at) =>
      separator === undefined || at === 0
        ? HEADING_GAP + (least[at] ?? 0)
        : partWidth(`${separator}${part.words}`)
    ),
    room: box.width - padding,
    text,
    whole: box.width,
    widthOf: (line) => box.widthOf(named(line), HEADING_WORDS_REM, bold ? 600 : undefined),
  });
  return { least: { lead: leadWidth, parts: least }, line: named(drawnLine(cut)), parts: drawn };
}

/**
 * The page's rule for an author (`AgentText.author`) as a plain line reads it, which is only
 * through the citation of a post in `cited`, which names its author, and the deleted line of a
 * post in `deleted`, which names its actor (`rowReferenceNames`). The rule is made anew at every
 * poll of the agent registry, though it names those actors alike almost every time, so the rule
 * read before is kept while `cited` and `deleted` stand and the new rule names every actor in
 * them as the kept one does.
 */
function useNamedActorsAuthor(
  cited: LineNames["cited"],
  deleted: LineNames["deleted"]
): AgentText["author"] {
  const { author } = useAgentText();
  // Each post's author and each deleted post's actor as `author` names them, the names their
  // citations and deleted lines draw, and null for one that names nobody, whose line names none
  // (`citedPostName`, `deletedLineText`): read again only where one of the three changes.
  const actors = useMemo(
    () =>
      JSON.stringify([
        ...[...cited.values()].map((post) =>
          post.author === undefined ? null : author(post.author)
        ),
        ...[...deleted.values()].map(({ by }) => (by === null ? null : author(by))),
      ]),
    [author, cited, deleted]
  );
  // biome-ignore lint/correctness/useExhaustiveDependencies: `author` is kept while `cited`, `deleted` and `actors` stand, since `actors` is everything `author` is read for here
  return useMemo(() => author, [actors, cited, deleted]);
}

/**
 * What a plain line of the issue `issueKey`'s page names the references it cites by
 * (`LineNames`), read from what the page published; `issueKey` is undefined for a line of no
 * issue's. It is the same object while nothing a line names a reference by changes, a poll of
 * the agent registry that names every post's author and every deleted post's actor alike
 * included (`useNamedActorsAuthor`).
 */
export function useIssueNames(issueKey: string | undefined): LineNames {
  const { ambiguous, cited, deleted, edited, lines, names } = useKnownReferences();
  const author = useNamedActorsAuthor(cited, deleted);
  const issues = useMemo(() => knownIssueKeys(names), [names]);
  return useMemo(
    () => ({ ambiguous, author, cited, deleted, edited, issue: issueKey, issues, lines, names }),
    [ambiguous, author, cited, deleted, edited, issueKey, issues, lines, names]
  );
}
