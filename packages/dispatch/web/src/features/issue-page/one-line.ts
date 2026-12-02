import { type RefObject, useLayoutEffect, useMemo, useState } from "react";

import { type AgentText, useAgentText } from "../refs/AgentName";
import { type KnownReferences, useKnownReferences } from "../refs/reference-names";
import { drawnLine, firstLineOf } from "./first-line";
import { withoutDirectiveLines } from "./RowText";
import {
  knownIssueKeys,
  rowReferenceNames,
  rowReferences,
  rowReferenceWords,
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
 */
export function useOneLineBox(tree: RefObject<HTMLElement | null>): OneLineBox | undefined {
  const [box, setBox] = useState<OneLineBox | undefined>(undefined);
  useLayoutEffect(() => {
    const element = tree.current;
    if (element === null) return;
    const context = document.createElement("canvas").getContext("2d");
    if (context === null) return;
    let width = element.getBoundingClientRect().width;
    // `faces`: the document's fonts changed, so the same family and width draw other widths.
    const read = (faces: boolean) => {
      const family = window.getComputedStyle(element).fontFamily;
      const rem = Number.parseFloat(window.getComputedStyle(document.documentElement).fontSize);
      if (!(width > 0 && rem > 0)) return;
      setBox((held) => {
        if (!faces && held?.width === width && held.rem === rem && held.family === family) {
          return held;
        }
        // Setting a canvas's font parses it, so a run of words in one size sets it once.
        let set = "";
        return {
          family,
          rem,
          width,
          widthOf: (text, size, weight) => {
            const font = `${weight === undefined ? "" : `${weight} `}${size * rem}px ${family}`;
            if (font !== set) {
              context.font = font;
              set = font;
            }
            return context.measureText(text).width;
          },
        };
      });
    };
    read(false);
    const fonts = "fonts" in document ? document.fonts : undefined;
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
    };
  }, [tree]);
  return box;
}

/** What a one-line entry draws of its node's first line, and where it draws it. */
export interface OneLineCut {
  /** Whether the node's text carries on past `line`, which the entry draws its ellipsis for
   *  where the line ends inside a sentence (`drawnLine`). */
  readonly cut: boolean;
  readonly line: string;
  /** Whether `line` ends at its sentence's end (`firstLineOf`'s `sentence`), after which the
   *  entry draws no ellipsis (`drawnLine`); a line cut at a word inside it ends at none. */
  readonly sentence: boolean;
  /** Whether the line is drawn on a line of its own under the row's other words, because
   *  beside them it has less room than its first word takes. */
  readonly under: boolean;
  /** Whether even that line of its own holds less than the first word, so the word wraps
   *  inside itself rather than have its tail hidden. */
  readonly wraps: boolean;
}

/** How far a sum of a row's parts may be from the browser's own layout of them, in pixels: each
 *  box is laid out to a fraction of a pixel the canvas does not round to. */
const ROUNDING = 1;

/**
 * The node's first line as a one-line entry draws it: `firstLineOf`'s line, cut again at a word
 * to the pixels the entry's own box leaves it (R1). The line is the longest run of its own
 * words, measured as it is drawn (`drawnLine`: with its ellipsis where the text carries on past
 * a line that ends inside a sentence), that fits beside the entry's other parts. Where those
 * leave it less than its first word it goes on a line of its own under them, where it has the
 * whole width; a first word no such line holds - a token as long as `firstLineOf` lets one be -
 * is drawn whole, wrapping inside itself, since a box that cut its tail would cut inside a
 * word, which is the one thing R1 bans.
 *
 * `widthOf` is how wide a run of the line's words is drawn; `before` and `after` are the pixels
 * the entry's other parts take on either side of the line, the gaps to it included; `room` is
 * the width the entry's parts share.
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
  if (first.line === "") return { ...first, under: false, wraps: false };
  const ends: number[] = [];
  for (let at = first.line.indexOf(" "); at > 0; at = first.line.indexOf(" ", at + 1)) {
    ends.push(at);
  }
  // The longest of the line's own words that fits `budget`. A run of more words is never
  // narrower than a run of fewer, so the runs are searched by halves; the whole line is read on
  // its own first, since it carries no ellipsis where the text ends with it or it is a whole
  // sentence. A run cut at a word inside the line ends inside its sentence (`sentence: false`),
  // so it is measured as `drawnLine` draws such a line: with its ellipsis, unless the author's
  // own ends it.
  const fitting = (
    budget: number
  ): { cut: boolean; line: string; sentence: boolean } | undefined => {
    if (widthOf(drawnLine(first)) <= budget) return first;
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
    return found === undefined
      ? undefined
      : { cut: true, line: first.line.slice(0, found), sentence: false };
  };
  const beside = fitting(room - before - after - ROUNDING);
  if (beside !== undefined) return { ...beside, under: false, wraps: false };
  const under = fitting(room - after - ROUNDING);
  if (under !== undefined) return { ...under, under: true, wraps: false };
  const word = ends[0];
  return word === undefined
    ? { ...first, under: true, wraps: true }
    : { cut: true, line: first.line.slice(0, word), sentence: false, under: true, wraps: true };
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
 * and none the page read as ambiguous) is named as the node's row in the outline names it
 * (`RowText.tsx`), by the same rule (`rowReferenceNames`, `rowReferenceWords`) from the same
 * published names (`LineNames`): an issue by its key, a space and its title; a block or a whole
 * document as its chip names it; a post by its citation, a deleted one's ending on its deleted
 * line; a post its author edited
 * with its mark; and a reference the page published no name for - a party, a target that is
 * gone or has not answered - as the words its author wrote (`RowReference.written`). So the
 * words `standIn` is given hold each bare address as its author wrote it (`lineWordsRaw`, and a
 * person's quote's `firstBlockWordsRaw`), since one already named leaves it nothing to name.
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
 *   two of its words, so a long title is cut at a word ("Read ACME-7 The new issue page…")
 *   rather than dropped whole or carried past the limit whole. A limit that falls inside a
 *   token, which only a token run into the words before it with no space can make, draws the
 *   whole word;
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
        const { key, words: name } = rowReferenceWords(one, known, issue, edited);
        // Each word of the name a token as long as the word, with the name's own spaces between
        // them, so a cut falls between two of its words and inside none.
        held += (key === undefined ? name : `${key} ${name}`)
          .split(" ")
          .map((word) =>
            names.length < STAND_INS ? tokenOf(word).repeat(word.length) : ownStandIns(word)
          )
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
 * (`heading-line.tsx`) and a Verification group's own heading - of `words`, after its shape where
 * it has one (`marked`) and its `lead` in bold, with `parts` at the line's end in the type of
 * counts: the whole first line with the parts beside it where they fit (`after`), else the first
 * line cut at a word to the whole width with the parts given way, so the name is cut last.
 * `shown`, the words of what the view shows while a state of its Filter menu is on, stands at the
 * line's end in that type too and never gives way, since the heading line says what is shown
 * (design part 5): the counts give way to it, and the name is cut at a word to leave it its room.
 * `padding` is the pixels the heading spends on its sides. Every reference is named as the
 * outline names it (`referenceStandIns`), but in the page's own words (`pageWords`). With no box
 * to measure in, the whole first line, the parts beside it.
 */
export function headingLineCut({
  box,
  lead,
  lineNames,
  marked,
  padding,
  pageWords,
  parts,
  shown,
  words,
}: {
  box: OneLineBox | undefined;
  lead: string | undefined;
  lineNames: LineNames;
  marked: boolean;
  padding: number;
  pageWords: boolean;
  parts: readonly string[];
  shown?: string;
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
  const widthOf = (part: string) => HEADING_GAP + box.widthOf(part, HEADING_PARTS_REM, 500);
  const kept = shown === undefined ? 0 : widthOf(shown);
  const after = parts.reduce((sum, part) => sum + widthOf(part), 0);
  const cutAt = (beside: number) =>
    oneLineCut({
      after: beside,
      before,
      room: box.width - padding,
      text,
      widthOf: (line) => box.widthOf(named(line), HEADING_WORDS_REM),
    });
  const beside = cutAt(kept + after);
  if (!beside.under && drawnLine(beside) === whole) return { after: true, line: named(whole) };
  return { after: false, line: named(drawnLine(cutAt(kept))) };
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
