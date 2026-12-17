import type { SourceEdit } from "./textarea-list-edits";
import { type Mark, markAtEdge } from "./textarea-list-inline";
import {
  ASCII_PUNCTUATION,
  type CellPair,
  classOf,
  type Delimiter,
  type FirstKind,
  firstKind,
  lengthClass,
  type Owner,
  type ParagraphRuns,
  pairCells,
  type RunMark,
  type ScopeCells,
  type Sequence,
} from "./textarea-list-pairing";
import { countBefore, type Inline } from "./textarea-list-reading";

/**
 * The stretches of cells the newline key's split inside marks checks with micromark's pairing
 * (`textarea-list-newline-mark-split.ts`, `textarea-list-pairing.ts`): the windows and what each
 * cell of them stands for, the keys of the pass's states, the backslashes literal backtick strings
 * take, and the sides of a split as the pass reads them from the run table.
 */

/** What a cell of a window the split checks stands for: a delimiter of a fixed mark or a literal
 *  character (`fixed`), the block of delimiters the key writes, by segment (`block`), a part of the
 *  person's delimiters the window checks against its segment (`part`, by its index among the
 *  window's parts), or a delimiter of the person's that the pass places but has not checked yet
 *  (`held`): by its segment, the segment's width up to its mark (`upto`), whether its mark is an
 *  emphasis, and how many cells of its person's run follow its mark's delimiter (`trail`); a
 *  stand-in for closers that walked past words the pass folded, which no window pairs (`reach`);
 *  or anything else (`other`). */
export type Tag =
  | { readonly kind: "fixed"; readonly owner: Owner }
  | { readonly kind: "block"; readonly seg: number }
  | { readonly kind: "part"; readonly part: number; readonly seg: number }
  | {
      readonly kind: "held";
      readonly seg: number;
      readonly upto: number;
      readonly emphasis: boolean;
      readonly trail: number;
    }
  | { readonly kind: "reach" }
  | { readonly kind: "other" };

/** A cell of a window: its character and what it stands for (`Tag`). */
export interface Cell {
  readonly char: string;
  readonly tag: Tag;
}

export const OTHER: Tag = { kind: "other" };

/** How micromark classes a character beside a run, an attention marker apart, as a run of `*` or
 *  `_` beside one can open or close where it could not otherwise. */
export type Neighbour = "space" | "word" | "mark" | "attention";

/** The class of the character `char` beside a run (`Neighbour`). */
export function neighbour(char: string | undefined): Neighbour {
  return char === "*" || char === "_" || char === "~" ? "attention" : classOf(char);
}

/** The run `cells` alone, between neighbours that give it micromark's flags `open` and `close`
 *  (`runFlags`), and a space after them. */
export function island(cells: readonly Cell[], open: boolean, close: boolean): Cell[] {
  const [before, after] =
    open && close ? [".", "."] : open ? [" ", "a"] : close ? ["a", " "] : [" ", " "];
  return [
    { char: before, tag: OTHER },
    ...cells,
    { char: after, tag: OTHER },
    { char: " ", tag: OTHER },
  ];
}

/** Whether micromark's pairs `pairs` of the window `cells` are the ones meant: each a fixed mark's
 *  own two delimiters at its width, or a part of the window's checked parts (`parts`, their
 *  lengths) taken by its own segment of the block; every checked part taken whole; every fixed
 *  mark both of whose delimiters stand in the window paired once; and nothing else paired. */
function meant(
  cells: readonly Cell[],
  pairs: readonly CellPair[],
  marks: ReadonlyMap<number, { readonly width: number }>,
  parts: readonly number[]
): boolean {
  const taken = parts.map(() => 0);
  const paired = new Map<number, number>();
  for (const pair of pairs) {
    const opens = cells.slice(pair.open[0], pair.open[1]).map((cell) => cell.tag);
    const closes = cells.slice(pair.close[0], pair.close[1]).map((cell) => cell.tag);
    const [o, c] = [opens[0], closes[0]];
    if (o.kind === "block" && c.kind === "part") {
      if (!opens.every((tag) => tag.kind === "block" && tag.seg === c.seg)) return false;
      if (!closes.every((tag) => tag.kind === "part" && tag.part === c.part)) return false;
      taken[c.part] += closes.length;
      continue;
    }
    if (o.kind === "part" && c.kind === "block") {
      if (!opens.every((tag) => tag.kind === "part" && tag.part === o.part)) return false;
      if (!closes.every((tag) => tag.kind === "block" && tag.seg === o.seg)) return false;
      taken[o.part] += opens.length;
      continue;
    }
    if (
      o.kind !== "fixed" ||
      c.kind !== "fixed" ||
      o.owner === "literal" ||
      c.owner === "literal"
    ) {
      return false;
    }
    const mark = o.owner.mark;
    const run = marks.get(mark);
    const sameMark = (tags: readonly Tag[], open: boolean) =>
      tags.every(
        (tag) =>
          tag.kind === "fixed" &&
          tag.owner !== "literal" &&
          tag.owner.mark === mark &&
          tag.owner.open === open
      );
    if (run === undefined || !sameMark(opens, true) || !sameMark(closes, false)) return false;
    if (opens.length !== run.width) return false;
    paired.set(mark, (paired.get(mark) ?? 0) + 1);
  }
  if (taken.some((count, index) => count !== parts[index])) return false;
  const sides = new Map<number, number>();
  for (const cell of cells) {
    if (cell.tag.kind === "fixed" && cell.tag.owner !== "literal") {
      const { mark, open } = cell.tag.owner;
      sides.set(mark, (sides.get(mark) ?? 0) | (open ? 1 : 2));
    }
  }
  for (const [mark, both] of sides) {
    if (both === 3 && paired.get(mark) !== 1) return false;
  }
  return true;
}

/** A stretch of words the split checks alone: its cells, the runs it tries as no closer, as their
 *  turn came in an earlier check, and those that open a mark that closes past it (`pairCells`). */
export interface Window {
  readonly cells: Cell[];
  readonly noClose: Set<number>;
  readonly fences: number[];
}

/** Whether `window` pairs as meant (`meant`), read with the resolver `first` first, its checked
 *  parts of the lengths `parts`; with micromark's pairs and the runs it reads in it. */
export function windowHolds(
  window: Window,
  first: FirstKind,
  marks: ReadonlyMap<number, { readonly width: number }>,
  parts: readonly number[]
) {
  const { pairs, sequences } = pairCells(
    window.cells.map((cell) => cell.char),
    first,
    window.noClose,
    window.fences
  );
  return { ok: meant(window.cells, pairs, marks, parts), pairs, sequences };
}

/** Cells that stand where a run of `beside` has a neighbour of class `kind` and pair with nothing:
 *  three tildes are an attention marker no strikethrough reads (`syntax.js:129`), and a run of `~`
 *  takes no attention marker's help, so a period stands for one there. */
export function standIn(kind: Neighbour, beside: string): Cell[] {
  const chars =
    kind === "space"
      ? [" "]
      : kind === "word"
        ? ["a"]
        : kind === "mark" || beside === "~"
          ? ["."]
          : ["~", "~", "~"];
  return chars.map((char) => ({ char, tag: OTHER }));
}

/** `cells` with a backslash before each delimiter character and backtick. */
export function escapedCells(cells: readonly Cell[]): Cell[] {
  return cells.flatMap((cell) =>
    /^[*_~`]$/.test(cell.char) ? [{ char: "\\", tag: OTHER }, cell] : [cell]
  );
}

/** The classes of the character beside a run, in the order of the split's verdict bits. */
export const CLASSES: readonly Neighbour[] = ["space", "word", "mark", "attention"];

/** A character of each class (`Neighbour`), for micromark's flags of a run beside it (`runFlags`). */
export const STAND: Readonly<Record<Neighbour, string>> = {
  attention: "*",
  mark: ".",
  space: " ",
  word: "a",
};

/** Whether the cell at `at` of `cells` is escaped: an odd run of backslashes stands before it. */
export function escapedAt(cells: readonly Cell[], at: number): boolean {
  let backslashes = 0;
  while (at - backslashes > 0 && cells[at - backslashes - 1].char === "\\") backslashes++;
  return backslashes % 2 === 1;
}

/** Whether the cell at `at` of `cells` is a delimiter character a run can hold. */
export function delimiterAt(cells: readonly Cell[], at: number): boolean {
  return /^[*_~]$/.test(cells[at]?.char ?? "") && !escapedAt(cells, at);
}

/** The first cell of the run of delimiters of `cells` that holds the cell at `at`. */
export function runStart(cells: readonly Cell[], at: number): number {
  let start = at;
  while (start > 0 && delimiterAt(cells, start - 1) && cells[start - 1].char === cells[at].char)
    start--;
  return start;
}

/** Past the last cell of the run of delimiters of `cells` that holds the cell at `at`. */
export function runEnd(cells: readonly Cell[], at: number): number {
  let end = at + 1;
  while (end < cells.length && cells[end].char === cells[at].char) end++;
  return end;
}

/** An opener the words leave alive, as the checks after it read it: its character, its length's
 *  rest modulo 3 (a strikethrough's whole length), and whether it can close. Any pair with it is
 *  wrong, and the rule of three reads no more of its length (`attention.js:69`). */
export interface Opener {
  readonly char: Delimiter;
  readonly rest: number;
  readonly closes: boolean;
}

/** The opener `sequence` leaves alive (`Opener`). */
export function openerOf(sequence: Sequence): Opener {
  const rest = sequence.char === "~" ? sequence.len : ((sequence.len - 1) % 3) + 1;
  return { char: sequence.char, closes: sequence.close, rest };
}

/** The openers `openers` as the closers after them meet them, one or two for each character. A
 *  closer passes them only where each blocks it, so their order does not count. For `*` and `_`,
 *  an opener blocks only the closers whose rest sums with its own to 3, and one that cannot close
 *  only those that can open; so two rests, or a rest of 3, block no closer, which an opener of
 *  rest 3 stands for, and one rest blocks as its openers that cannot close do. A strikethrough's
 *  opener blocks the closers of the other length. */
export function openerClass(openers: readonly Opener[]): Opener[] {
  const kept: Opener[] = [];
  for (const char of ["*", "_", "~"] as const) {
    const own = openers.filter((opener) => opener.char === char);
    const rests = new Set(own.map((opener) => opener.rest));
    if (char === "~") {
      for (const rest of [1, 2]) if (rests.has(rest)) kept.push({ char, closes: false, rest });
    } else if (rests.size > 1 || rests.has(3)) {
      kept.push({ char, closes: false, rest: 3 });
    } else if (own.length > 0) {
      kept.push({ char, closes: own.every((opener) => opener.closes), rest: own[0].rest });
    }
  }
  return kept;
}

/** The key of the openers `openers`, in their class (`openerClass`). */
export function openersKey(openers: readonly Opener[]): string {
  return openers.map((opener) => `${opener.char}${opener.rest}${opener.closes ? "c" : ""}`).join();
}

/** `window` with a run alone for each of `openers`, none tried as a closer. */
export function withAlive(window: Window, openers: readonly Opener[]): Window {
  for (const { char, closes, rest } of openers) {
    window.noClose.add(window.cells.length + 1);
    const run = Array.from({ length: rest }, () => ({ char, tag: OTHER }));
    window.cells.push(...island(run, true, closes));
  }
  return window;
}

/** A count of a run's placed cells in the classes the checks still to come tell apart, where
 *  delimiters of the person's stand in the run on the side a segment walks it from last (`lead`
 *  on the left, the trail on the right). A segment walks a part two cells at a time while both
 *  have more than one left, then one; so it stops right at those delimiters or not by the count's
 *  parity and rest modulo 3, and from six cells on it meets every rest at which the rule of three
 *  can stop it (`attention.js:69`, `:74`). Where none stand there, the walk ends with the part, and
 *  its length's class tells all (`lengthClass`). */
export function heldCount(count: number): number {
  return count < 12 ? count : 6 + (count % 6);
}

/** A segment's width outside a run of its placed cells, in the classes the checks tell apart:
 *  none, or its rest modulo 3, the rule of three's only reading of the segment's cells left once
 *  the run has taken its own. */
export function outsideWidth(width: number): number {
  return width === 0 ? 0 : ((width - 1) % 3) + 1;
}

/** `cells`, a side's cells in text order (`right` for the right side), with each stretch of
 *  placed cells of one character and segment written in its class, as the checks still to come
 *  read it: as many cells as its count's class (`heldCount`, or `lengthClass` where no delimiter
 *  of its character follows it on the right or precedes it on the left), each with the segment's
 *  width up to the stretch made of that count and the width outside it (`outsideWidth`), its
 *  emphasis, and the cells after it in its person's run (`trail`) on its last cell. A segment's
 *  cells outside the stretch are the width its least `upto` leaves without the cells of that mark.
 *  Undefined where a stretch holds two emphases, which one run reads as a strong. */
export function canonicalHeld(cells: readonly Cell[], right: boolean): Cell[] | undefined {
  const out: Cell[] = [];
  for (let at = 0; at < cells.length; ) {
    const first = cells[at];
    if (first.tag.kind !== "held") {
      out.push(first);
      at++;
      continue;
    }
    const { seg } = first.tag;
    const tags: Extract<Tag, { kind: "held" }>[] = [];
    for (; at < cells.length; at++) {
      const { char, tag } = cells[at];
      if (char !== first.char || tag.kind !== "held" || tag.seg !== seg) break;
      tags.push(tag);
    }
    const emphases = tags.filter((tag) => tag.emphasis).length;
    if (emphases > 1) return undefined;
    const beside = right ? at : at - tags.length - 1;
    const walled = cells[beside]?.char === first.char && delimiterAt(cells, beside);
    const least = Math.min(...tags.map((tag) => tag.upto));
    const outside = least - tags.filter((tag) => tag.upto === least).length;
    const count = walled ? heldCount(tags.length) : lengthClass(tags.length);
    const upto = outsideWidth(outside) + count;
    const trail = Math.max(...tags.map((tag) => tag.trail));
    for (let n = 0; n < count; n++) {
      const tag: Tag = {
        emphasis: n < emphases,
        kind: "held",
        seg,
        trail: n === count - 1 ? trail : 0,
        upto,
      };
      out.push({ char: first.char, tag });
    }
  }
  return out;
}

/** The codes of a pass state's key for `cells`: each cell's character and what it stands for, a
 *  run of cells alike as one code with its count, exact for the cells the pass placed and checks,
 *  which it keeps in their classes (`heldCount`), and in its length's class for the person's
 *  (`lengthClass`); `held` gives the code of a cell the pass placed. A fixed mark is named by the
 *  order in which the calls sharing `names` meet it, so the keys of like words agree whichever
 *  marks of the paragraph they hold. */
export function cellsKey(
  cells: readonly Cell[],
  held: (tag: Extract<Tag, { kind: "held" }>) => string,
  names: Map<number, number> = new Map()
): string {
  const name = (mark: number) => {
    const known = names.get(mark);
    if (known !== undefined) return known;
    names.set(mark, names.size);
    return names.size - 1;
  };
  const codes: string[] = [];
  let previous = "";
  let exact = false;
  let count = 0;
  const flush = () => {
    if (count > 0) codes.push(`${previous}*${exact ? count : lengthClass(count)}`);
  };
  for (const cell of cells) {
    const { tag } = cell;
    const code =
      cell.char +
      (tag.kind === "held"
        ? `h${held(tag)}`
        : tag.kind === "fixed"
          ? tag.owner === "literal"
            ? "l"
            : `m${name(tag.owner.mark)}${tag.owner.open ? "o" : "c"}`
          : tag.kind === "other"
            ? ""
            : tag.kind);
    if (code === previous) {
      count++;
      continue;
    }
    flush();
    previous = code;
    exact = tag.kind === "held" || tag.kind === "part";
    count = 1;
  }
  flush();
  return codes.join("|");
}

/** The backslashes literal backtick strings take at a split, so that no code span opens that the
 *  person's text did not hold, as a code span runs from a backtick string to the next one of its
 *  length (CommonMark 6.1) and an escaped backtick opens none: where the cut divides a string,
 *  the earlier literal string on the left that its left part, at its new length, would close (a
 *  backslash in a code span escapes nothing, so the opener takes them), and its right part where a
 *  later string of that length follows; and a string the new item's words open with, where the
 *  escape pass's backslash before its first backtick (`openingEscaped`) leaves the rest to open a
 *  code span. Returns each side's edits; the words of `cells` before `cut` and from `resume` on
 *  are the two sides'. */
export function backtickEscapes(
  text: string,
  cells: ScopeCells,
  cut: number,
  resume: number,
  openingEscaped: boolean
): { readonly left: SourceEdit[]; readonly right: SourceEdit[] } {
  const strings: { readonly from: number; readonly to: number; readonly literal: boolean }[] = [];
  for (let at = 0; at < cells.chars.length; at++) {
    if (cells.chars[at] !== "`") continue;
    const offset = cells.offsets[at];
    if (cells.owners[at] === "literal") {
      let to = offset + 1;
      while (
        cells.owners[at + 1] === "literal" &&
        cells.chars[at + 1] === "`" &&
        cells.offsets[at + 1] === to
      ) {
        at++;
        to++;
      }
      strings.push({ from: offset, literal: true, to });
    } else if (
      cells.chars[at + 1] === "a" &&
      cells.offsets[at + 1] === offset + 1 &&
      text[offset - 1] !== "\\"
    ) {
      strings.push({
        from: offset,
        literal: false,
        to: offset + (/^`+/.exec(text.slice(offset))?.[0].length ?? 1),
      });
      at += 2;
    }
  }
  const left: SourceEdit[] = [];
  const right: SourceEdit[] = [];
  const backslashed = (from: number, to: number): SourceEdit => ({
    end: to,
    start: from,
    text: "\\`".repeat(to - from),
  });
  for (const string of strings) {
    if (!string.literal) continue;
    if (string.from < cut && cut < string.to) {
      const length = cut - string.from;
      const opener = strings.find(
        (other) => other.literal && other.to <= string.from && other.to - other.from === length
      );
      if (opener !== undefined) left.push(backslashed(opener.from, opener.to));
    }
    if (string.from <= resume && resume < string.to) {
      const length = string.to - resume - (openingEscaped ? 1 : 0);
      if (
        (string.from < resume || openingEscaped) &&
        length > 0 &&
        strings.some((other) => other.from >= string.to && other.to - other.from === length)
      ) {
        right.push(backslashed(resume, string.to));
      }
    }
  }
  return { left, right };
}

/** A mark whose character a side's pass chooses: its run-table mark, its delimiter in the side's
 *  words (`own`), and, for a mark at the edge, its other delimiter, beside the block (`block`). */
export interface Unknown {
  readonly mark: RunMark;
  readonly own: readonly [number, number];
  readonly block: readonly [number, number] | undefined;
}

/** A person's run of a side that holds the delimiters of the unknowns `first` to `last`: the cells
 *  of the run before them (`lead`) and after them (`trail`), each with its offset in the text. */
export interface Group {
  readonly first: number;
  readonly last: number;
  readonly lead: readonly Cell[];
  readonly trail: readonly Cell[];
  readonly leadOffsets: readonly number[];
  readonly trailOffsets: readonly number[];
}

/** A side of one scope of a split, as the pass reads it: its unknowns, outermost first; its
 *  groups, in the same order, and the group of each unknown (`groupOf`); the cells of the words
 *  between them (`gaps`), `gaps[g]` on group `g`'s outer side and `gaps[g + 1]` on its inner side,
 *  the side of the block, so `gaps[0]` holds the words farthest from the block and the last gap
 *  those that touch it; how many literal delimiters of one character stand in that last gap right
 *  beside the block (`edge`); the class of the character beside the block's outer end (`outer`);
 *  the resolver micromark runs first; whether the escape pass puts a backslash before the side's
 *  first character (`openingEscaped`); and the run table's marks. Each cell's character is the
 *  one `standFor` reads in its place. */
export interface Side {
  readonly right: boolean;
  readonly unknowns: readonly Unknown[];
  readonly groups: readonly Group[];
  readonly groupOf: readonly number[];
  readonly gaps: readonly (readonly Cell[])[];
  readonly gapOffsets: readonly (readonly number[])[];
  readonly edge: number;
  readonly outer: Neighbour;
  readonly first: FirstKind;
  readonly openingEscaped: boolean;
  readonly marks: ReadonlyMap<number, RunMark>;
}

/** The character micromark's pairing reads alike with `char`: a delimiter, a backslash or a
 *  backtick itself, else one of its class (`classOf`), ASCII punctuation kept apart as the only
 *  one a backslash escapes; so words that pair alike give a pass the same cells. */
function standFor(char: string): string {
  if (/^[*_~\\`]$/.test(char)) return char;
  const kind = classOf(char);
  if (kind !== "mark") return kind === "space" ? " " : "a";
  return ASCII_PUNCTUATION.test(char) ? "." : "§";
}

/** The cells of a scope that a side's words take: from `from` to `to`, with the characters
 *  `prefix` before them and `suffix` after them, which stand for a link or a code span beside the
 *  block or for a link's brackets. */
interface Region {
  readonly from: number;
  readonly to: number;
  readonly prefix: readonly string[];
  readonly suffix: readonly string[];
}

/** The side of scope `scope` of `runs` (`Side`) for the unknowns `unknownMarks`, its words the
 *  region `region`, with `outer` the character beside the block's outer end. */
function sideOf(
  runs: ParagraphRuns,
  right: boolean,
  scope: number,
  unknownMarks: readonly { readonly mark: Mark; readonly edge: boolean }[],
  region: Region,
  outer: string,
  openingEscaped: boolean
): Side {
  const cells = runs.scopes[scope];
  const inRegion = new Set(cells.offsets.slice(region.from, region.to));
  const unknowns = unknownMarks.flatMap(({ edge, mark }): Unknown[] => {
    const run = runs.marks.get(mark.start);
    if (run === undefined) return [];
    const open = [run.start, run.start + run.width] as const;
    const close = [run.end - run.width, run.end] as const;
    const own = right ? close : open;
    // A writer's cut can leave a mark's delimiter on this side out of the side's words; then the
    // side holds none of its delimiters to choose.
    for (let at = own[0]; at < own[1]; at++) if (!inRegion.has(at)) return [];
    return [{ block: edge ? (right ? open : close) : undefined, mark: run, own }];
  });
  const owner = new Map<number, number>();
  for (const [index, unknown] of unknowns.entries()) {
    for (let at = unknown.own[0]; at < unknown.own[1]; at++) owner.set(at, index);
  }
  const words: { readonly cell: Cell; readonly offset: number }[] = [
    ...region.prefix.map((char) => ({ cell: { char: standFor(char), tag: OTHER }, offset: -1 })),
  ];
  for (let at = region.from; at < region.to; at++) {
    const held = cells.owners[at];
    words.push({
      cell: {
        char: standFor(cells.chars[at]),
        tag: held === undefined ? OTHER : { kind: "fixed", owner: held },
      },
      offset: cells.offsets[at],
    });
  }
  words.push(
    ...region.suffix.map((char) => ({ cell: { char: standFor(char), tag: OTHER }, offset: -1 }))
  );
  const groups: Group[] = [];
  const gaps: (typeof words)[] = [];
  let gap: typeof words = [];
  for (let at = 0; at < words.length; ) {
    if (!owner.has(words[at].offset)) {
      gap.push(words[at]);
      at++;
      continue;
    }
    const char = words[at].cell.char;
    const fixed = (entry: (typeof words)[number]) =>
      entry.cell.char === char && entry.cell.tag.kind === "fixed" && !owner.has(entry.offset);
    let from = gap.length;
    while (from > 0 && fixed(gap[from - 1])) from--;
    const lead = gap.splice(from);
    gaps.push(gap);
    const members: number[] = [];
    while (at < words.length && words[at].cell.char === char && owner.has(words[at].offset)) {
      members.push(owner.get(words[at].offset) ?? 0);
      at++;
    }
    const trail: typeof words = [];
    while (at < words.length && fixed(words[at])) trail.push(words[at++]);
    groups.push({
      first: Math.min(...members),
      last: Math.max(...members),
      lead: lead.map((entry) => entry.cell),
      leadOffsets: lead.map((entry) => entry.offset),
      trail: trail.map((entry) => entry.cell),
      trailOffsets: trail.map((entry) => entry.offset),
    });
    gap = [];
  }
  gaps.push(gap);
  if (right) {
    groups.reverse();
    gaps.reverse();
  }
  const near = gaps[gaps.length - 1];
  const besideChar = right ? near[0]?.cell.char : near.at(-1)?.cell.char;
  const literal = (entry: (typeof words)[number] | undefined) =>
    entry !== undefined &&
    entry.cell.char === besideChar &&
    /^[*_~]$/.test(entry.cell.char) &&
    entry.cell.tag.kind === "fixed" &&
    entry.cell.tag.owner === "literal";
  let edge = 0;
  while (literal(right ? near[edge] : near[near.length - 1 - edge])) edge++;
  const block = unknowns.flatMap(({ mark }) => [...mark.char.repeat(mark.width)]);
  const groupOf: number[] = [];
  for (const [at, group] of groups.entries()) {
    for (let index = group.first; index <= group.last; index++) groupOf[index] = at;
  }
  // A paragraph's resolvers run in the order its words first use them, a link's words included,
  // which its cells hold only as stand-ins; a link's words resolve strikethrough first.
  const placed = words.filter((entry) => entry.offset >= 0);
  const [low, high] = [placed[0]?.offset ?? 0, placed.at(-1)?.offset ?? -1];
  const linked = runs.scopes.flatMap((other, at) =>
    at === scope
      ? []
      : other.offsets.flatMap((offset, index) =>
          low < offset && offset < high ? [{ char: other.chars[index], offset }] : []
        )
  );
  const read = [
    ...region.prefix,
    ...[...placed.map(({ cell, offset }) => ({ char: cell.char, offset })), ...linked]
      .sort((a, b) => a.offset - b.offset)
      .map((entry) => entry.char),
    ...region.suffix,
  ];
  return {
    edge,
    first:
      scope !== 0
        ? "strike"
        : (firstKind(right ? [...block, ...read] : [...read, ...block.reverse()]) ?? "attention"),
    gapOffsets: gaps.map((each) => each.map((entry) => entry.offset)),
    gaps: gaps.map((each) => each.map((entry) => entry.cell)),
    groupOf,
    groups,
    marks: runs.marks,
    openingEscaped: openingEscaped && unknowns.length === 0,
    outer: neighbour(outer),
    right,
    unknowns,
  };
}

/** What a split writes at its cut, as the module reads the writer's place: the marks the cut
 *  stands in, outermost first; where the split item's words end (`cut`) and the new item's words
 *  start (`resume`); the character right after the split item's last closing delimiter (`after`,
 *  "" at the line's end) and, inside a link, after the closing ones inside it (`innerAfter`);
 *  right before the new item's first opening delimiter (`before`, "" at the line's start) and,
 *  inside a link, before the opening ones inside it (`innerBefore`); and whether the escape pass
 *  will put a backslash before the new item's words, which open block syntax (`openingEscaped`). */
export interface MarkCut {
  readonly marks: readonly Mark[];
  readonly cut: number;
  readonly resume: number;
  readonly after: string;
  readonly innerAfter: string;
  readonly before: string;
  readonly innerBefore: string;
  readonly openingEscaped: boolean;
}

/** The marks among the words `nodes` that close right at `at` (`end`) or open right there,
 *  outermost first, each inside the one before it (`markAtEdge`): their delimiters stand right
 *  beside those the key writes there. */
function edgeMarks(text: string, nodes: readonly Inline[], at: number, end: boolean): Mark[] {
  const marks: Mark[] = [];
  let mark = markAtEdge(text, nodes, at, end);
  while (mark !== undefined) {
    marks.push(mark);
    mark = markAtEdge(text, nodes, end ? mark.wordsEnd : mark.wordsStart, end);
  }
  return marks;
}

/** The sides of the split `cut` (`Side`): for the paragraph's words, and for a link's words where
 *  the cut stands in a link, its left and right side, with the marks the cut stands in that hold
 *  their delimiters there (`stack`), and whether the cut itself stands there, outside a code span,
 *  where a backtick string can stand at it (`ticks`). */
export function splitSides(
  text: string,
  nodes: readonly Inline[],
  runs: ParagraphRuns,
  cut: MarkCut
) {
  const { marks } = cut;
  const linkAt = marks.findIndex((mark) => mark.kind === "link");
  const link = linkAt === -1 ? undefined : marks[linkAt];
  const inner = marks.at(-1);
  const code = inner?.kind === "code" ? inner : undefined;
  const flanking = inner?.kind === "flanking";
  const closed = flanking ? edgeMarks(text, nodes, cut.cut, true) : [];
  const opened = flanking ? edgeMarks(text, nodes, cut.resume, false) : [];
  const flankingOf = (inside: (index: number) => boolean) =>
    marks.filter((mark, index) => mark.kind === "flanking" && inside(index));
  const levels = [
    {
      innermost: link === undefined,
      scope: 0,
      stack: flankingOf((index) => link === undefined || index < linkAt),
    },
  ];
  const linkScope = link === undefined ? undefined : runs.linkScopes.get(link.start);
  if (linkScope !== undefined) {
    levels.push({
      innermost: true,
      scope: linkScope,
      stack: flankingOf((index) => index > linkAt),
    });
  }
  const width = (list: readonly Mark[]) =>
    list.reduce((sum, mark) => sum + (runs.marks.get(mark.start)?.width ?? 0), 0);
  const codeCells = ["`", "a", "`"];
  const linkCells = (mark: Mark) => ["[", "a", text[mark.end - 1] === ")" ? ")" : "]"];
  const span = (
    from: number,
    to: number,
    prefix: readonly string[],
    suffix: readonly string[]
  ) => ({
    from,
    prefix,
    suffix,
    to,
  });
  return levels.map(({ innermost, scope, stack }) => {
    const cells = runs.scopes[scope];
    const end = cells.chars.length;
    const cellAt = (offset: number) => countBefore(cells.offsets, offset, false);
    const outside = (mark: Mark) => !stack.some((each) => each.start === mark.start);
    const edgeLeft = innermost ? closed.filter(outside) : [];
    const edgeRight = innermost ? opened.filter(outside) : [];
    const [prefix, suffix] = scope === 0 ? [[], []] : [["["], ["]"]];
    const leftRegion =
      scope === 0 && link !== undefined
        ? span(0, cellAt(link.start), [], linkCells(link))
        : code !== undefined && innermost
          ? span(0, cellAt(code.start), prefix, codeCells)
          : span(0, cellAt(cut.cut - width(edgeLeft)), prefix, []);
    const rightRegion =
      scope === 0 && link !== undefined
        ? span(cellAt(link.end), end, linkCells(link), [])
        : code !== undefined && innermost
          ? span(cellAt(code.end), end, codeCells, suffix)
          : span(cellAt(cut.resume + width(edgeRight)), end, [], suffix);
    const unknownsOf = (edges: readonly Mark[]) => [
      ...stack.map((mark) => ({ edge: false, mark })),
      ...edges.map((mark) => ({ edge: true, mark })),
    ];
    const leftOuter = innermost && scope !== 0 ? cut.innerAfter : cut.after;
    const rightOuter = scope === 0 ? cut.before : cut.innerBefore;
    const opening = cut.openingEscaped && scope === 0;
    return {
      left: sideOf(runs, false, scope, unknownsOf(edgeLeft), leftRegion, leftOuter, false),
      right: sideOf(runs, true, scope, unknownsOf(edgeRight), rightRegion, rightOuter, opening),
      scope,
      stack,
      ticks: innermost && code === undefined,
    };
  });
}
