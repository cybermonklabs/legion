import { sourceLine } from "./textarea-list-box-reading";
import type { SourceEdit } from "./textarea-list-edits";
import { type Mark, markAtEdge } from "./textarea-list-inline";
import type { Inline } from "./textarea-list-reading";

/**
 * The run table of a paragraph's words for the newline key's split inside marks
 * (`textarea-list-newline-mark-split.ts`), read from the box's reading of the whole text, so a
 * reference and a footnote call are what the text's definitions make them, and micromark 4.0.2's
 * pairing of delimiter runs as arithmetic over characters, with no parse.
 */

/** A delimiter character of strong and emphasis, `*` or `_`, or of strikethrough, `~`. */
export type Delimiter = "*" | "_" | "~";

/** Which resolver micromark runs first over a paragraph's words: the construct first used in them
 *  (`create-tokenizer.js`, `addResult`). Inside a link's words, strikethrough first (`insideSpan`,
 *  where an extension's constructs go before the core's). */
export type FirstKind = "attention" | "strike";

/** What a cell of a scope's words is to the split: a delimiter of a mark of the box's reading, by
 *  the mark's start and whether it opens it, or a literal delimiter character, a backtick of a
 *  string no code span holds among them. */
export type Owner = { readonly mark: number; readonly open: boolean } | "literal";

/** A strong, emphasis or strikethrough mark of the box's reading: where it starts and ends, how
 *  many delimiter characters each side holds (`width`), its character, the scope its delimiters
 *  stand in, and the mark of the same kind it stands right inside, where it does (`sameKindParent`). */
export interface RunMark {
  readonly start: number;
  readonly end: number;
  readonly width: number;
  readonly char: Delimiter;
  readonly scope: number;
  readonly sameKindParent: number | undefined;
}

/** The words of one scope, the paragraph's or a link's, as cells in source order: each one character
 *  as micromark reads it beside a delimiter run (`chars`), its offset in the text (`offsets`), and
 *  its owner where it is a delimiter character (`owners`). A line ending with the next line's
 *  containers and blanks is one space, as micromark's previous code there is the line ending; an
 *  escape keeps its backslash and character; a code span, an HTML tag, a picture, an autolink, a
 *  footnote call, a collapsed or shortcut reference, and a link, whose words are a scope of their
 *  own, is its first character, a word character and its last character. */
export interface ScopeCells {
  readonly chars: readonly string[];
  readonly offsets: readonly number[];
  readonly owners: readonly (Owner | undefined)[];
}

/** A paragraph's run table (`paragraphRuns`): its scopes, the first the paragraph's own words, a
 *  link's scope by the link's start (`linkScopes`), and its marks by their start. */
export interface ParagraphRuns {
  readonly scopes: readonly ScopeCells[];
  readonly linkScopes: ReadonlyMap<number, number>;
  readonly marks: ReadonlyMap<number, RunMark>;
}

const ASCII_PUNCTUATION = /^[!-/:-@[-`{-~]$/;

/** The placeholder of a delimiter character inside a construct the split keeps whole. */
function inert(char: string): string {
  return char === "*" || char === "_" || char === "~" ? "." : char;
}

/** The run table of the words `nodes` of `text` (`ParagraphRuns`), in one walk. */
export function paragraphRuns(text: string, nodes: readonly Inline[]): ParagraphRuns {
  const scopes: { chars: string[]; offsets: number[]; owners: (Owner | undefined)[] }[] = [];
  const linkScopes = new Map<number, number>();
  const marks = new Map<number, RunMark>();
  const scopeOf = () => {
    scopes.push({ chars: [], offsets: [], owners: [] });
    return scopes.length - 1;
  };
  const visit = (
    level: readonly Inline[],
    scope: number,
    parent: { readonly type: string; readonly start: number } | undefined
  ) => {
    const cells = scopes[scope];
    const push = (char: string, offset: number, owner?: Owner) => {
      cells.chars.push(char);
      cells.offsets.push(offset);
      cells.owners.push(owner);
    };
    const atom = (start: number, end: number) => {
      push(inert(text[start] ?? "a"), start);
      push("a", start + 1);
      push(inert(text[end - 1] ?? "a"), end - 1);
    };
    for (const node of level) {
      const start = node.position?.start.offset;
      const end = node.position?.end.offset;
      if (start === undefined || end === undefined) continue;
      if (node.type === "text") {
        let at = start;
        while (at < end) {
          const char = text[at];
          if (char === "\\" && ASCII_PUNCTUATION.test(text[at + 1] ?? "") && at + 1 < end) {
            push("\\", at);
            push(text[at + 1], at + 1);
            at += 2;
          } else if (char === "\r" || char === "\n") {
            push(" ", at);
            const next = text.indexOf("\n", at) + 1;
            at = next === 0 ? end : sourceLine(text, next).contentStart;
            while (text[at] === " " || text[at] === "\t") at++;
          } else if (char === "*" || char === "_" || char === "~" || char === "`") {
            push(char, at, "literal");
            at++;
          } else {
            const code = text.codePointAt(at) ?? 0;
            const width = code > 0xffff ? 2 : 1;
            push(text.slice(at, at + width), at);
            at += width;
          }
        }
      } else if (node.type === "emphasis" || node.type === "strong" || node.type === "delete") {
        const char = text[start] as Delimiter;
        const width =
          node.type === "emphasis"
            ? 1
            : node.type === "strong"
              ? 2
              : (/^~*/.exec(text.slice(start))?.[0].length ?? 1);
        marks.set(start, {
          char,
          end,
          sameKindParent: parent?.type === node.type ? parent.start : undefined,
          scope,
          start,
          width,
        });
        for (let at = start; at < start + width; at++)
          push(text[at], at, { mark: start, open: true });
        visit(node.children, scope, { start, type: node.type });
        for (let at = end - width; at < end; at++) push(text[at], at, { mark: start, open: false });
      } else if (
        (node.type === "link" && text[start] === "[") ||
        (node.type === "linkReference" && node.referenceType === "full")
      ) {
        atom(start, end);
        const inner = scopeOf();
        linkScopes.set(start, inner);
        visit(node.children, inner, undefined);
      } else if (node.type === "break") {
        if (text[start] === "\\") push("\\", start);
        push(" ", text[start] === "\\" ? start + 1 : start);
      } else {
        atom(start, end);
      }
    }
  };
  visit(nodes, scopeOf(), undefined);
  return { linkScopes, marks, scopes };
}

/** The index of the first cell of `cells` at or past `offset`. */
export function cellAt(cells: ScopeCells, offset: number): number {
  let low = 0;
  let high = cells.offsets.length;
  while (low < high) {
    const middle = (low + high) >> 1;
    if (cells.offsets[middle] < offset) low = middle + 1;
    else high = middle;
  }
  return low;
}

/** How micromark classes a character beside a delimiter run: a word character, Unicode
 *  whitespace, a line's start or end included, or Unicode punctuation or a symbol
 *  (`classifyCharacter`). */
function classOf(char: string | undefined): "word" | "space" | "mark" {
  if (char === undefined || char === "" || /^\s/u.test(char)) return "space";
  return /^[\p{P}\p{S}]/u.test(char) ? "mark" : "word";
}

/** Whether a run of `char` between the characters `before` and `after` can open (`open`) or close
 *  (`close`) a mark, as micromark reads delimiters (`attention.js:216-219`, `syntax.js:137-138`):
 *  a line's start or end is whitespace, and for `*` and `_`, another delimiter character beside
 *  the run lets it open or close on that side, where the flanking rules alone would not; `_`
 *  opens inside a word only after punctuation and closes inside one only before it. */
export function runFlags(char: Delimiter, before: string | undefined, after: string | undefined) {
  const b = classOf(before);
  const a = classOf(after);
  const open = a === "word" || (a === "mark" && b !== "word");
  const close = b === "word" || (b === "mark" && a !== "word");
  if (char === "~") return { close, open };
  const opens = open || /^[*_~]/.test(after ?? "");
  const closes = close || /^[*_~]/.test(before ?? "");
  if (char === "*") return { close: closes, open: opens };
  return { close: closes && (a !== "word" || !opens), open: opens && (b !== "word" || !closes) };
}

/** A run of delimiters as micromark tokenizes it among cells (`pairCells`): its character, its
 *  first cell (`first`) and how many it has (`length`), the first of the characters it has left
 *  (`start`) and how many (`len`), whether it can open and close, whether it is still a sequence
 *  (`alive`), whether it is tried as a closer when reached (`closes`), and whether a pair that
 *  closes past the cells took it out (`fenced`). */
export interface Sequence {
  readonly char: Delimiter;
  readonly first: number;
  readonly length: number;
  start: number;
  len: number;
  readonly open: boolean;
  readonly close: boolean;
  alive: boolean;
  readonly closes: boolean;
  fenced: boolean;
}

/** Two runs micromark pairs (`pairCells`): the cells of the opening delimiters and of the closing
 *  ones, each from its first cell to past its last. */
export interface CellPair {
  readonly open: readonly [number, number];
  readonly close: readonly [number, number];
}

const NO_CELLS: ReadonlySet<number> = new Set();

/** What micromark pairs among `cells`, characters of one scope's words, with the resolver
 *  `first` runs first, as its attention construct and GFM's strikethrough pair them
 *  (`attention.js`, `syntax.js`): runs of `*` or `_` of any length and of one or two `~` (three or
 *  more never strike, and a `~` right after an unescaped `~` starts none), a closer pairing with
 *  the nearest opener of its character that the rule of three on the runs' remaining lengths does
 *  not skip (strikethrough: of its length), two characters where both have two or more left, and
 *  every run between becoming words once a pair forms, after strikethrough then attention pair
 *  among them. A run whose first cell `noClose` holds is not tried as a closer, as one whose turn
 *  came before. A run whose first cell `fences` holds opens a mark that closes past the cells:
 *  once the resolver `first` names has run over them, the runs after it pair among themselves and
 *  become words, the last fence first, as they do when that mark's pair forms. Returns the pairs
 *  and every run (`Sequence`). */
export function pairCells(
  cells: readonly string[],
  first: FirstKind,
  noClose: ReadonlySet<number> = NO_CELLS,
  fences: readonly number[] = []
): { readonly pairs: CellPair[]; readonly sequences: readonly Sequence[] } {
  const list: Sequence[] = [];
  let previous: string | undefined;
  let escaped = false;
  for (let at = 0; at < cells.length; ) {
    const char = cells[at];
    if (char === "\\" && ASCII_PUNCTUATION.test(cells[at + 1] ?? "")) {
      previous = cells[at + 1];
      escaped = true;
      at += 2;
      continue;
    }
    if (char === "*" || char === "_" || char === "~") {
      let past = at;
      while (cells[past] === char) past++;
      const length = past - at;
      const startsNone = char === "~" && previous === "~" && !escaped;
      if (char === "~" && (startsNone || length > 2)) {
        previous = "~";
        escaped = false;
        at = startsNone ? at + 1 : past;
        continue;
      }
      const { close, open } = runFlags(char, previous, cells[past]);
      list.push({
        alive: true,
        char,
        close,
        closes: close && !noClose.has(at),
        fenced: false,
        first: at,
        len: length,
        length,
        open,
        start: at,
      });
      previous = char;
      escaped = false;
      at = past;
      continue;
    }
    previous = char;
    escaped = false;
    at++;
  }
  const pairs: CellPair[] = [];
  const resolve = (from: number, to: number, kind: FirstKind) => {
    for (let index = from; index < to; index++) {
      const closer = list[index];
      const strike = closer.char === "~";
      if (!closer.alive || !closer.closes || closer.len === 0 || strike !== (kind === "strike")) {
        continue;
      }
      for (let open = index - 1; open >= from; open--) {
        const opener = list[open];
        if (!opener.alive || opener.len === 0 || !opener.open || opener.char !== closer.char)
          continue;
        if (strike) {
          if (opener.len !== closer.len) continue;
        } else if (
          (opener.close || closer.open) &&
          closer.len % 3 !== 0 &&
          (opener.len + closer.len) % 3 === 0
        ) {
          continue;
        }
        const use = strike ? closer.len : opener.len > 1 && closer.len > 1 ? 2 : 1;
        const openEnd = opener.start + opener.len;
        pairs.push({
          close: [closer.start, closer.start + use],
          open: [openEnd - use, openEnd],
        });
        inside(open + 1, index);
        opener.len -= use;
        closer.len -= use;
        closer.start += use;
        if (opener.len === 0) opener.alive = false;
        if (closer.len === 0) closer.alive = false;
        else index--;
        break;
      }
    }
  };
  const inside = (from: number, to: number) => {
    resolve(from, to, "strike");
    resolve(from, to, "attention");
    for (let index = from; index < to; index++) list[index].alive = false;
  };
  resolve(0, list.length, first);
  const fenced = [
    ...new Set(
      fences.map((cell) =>
        list.findIndex(
          (sequence) => sequence.first <= cell && cell < sequence.first + sequence.length
        )
      )
    ),
  ]
    .filter((index) => index !== -1)
    .sort((a, b) => b - a);
  for (const fence of fenced) {
    resolve(fence + 1, list.length, "strike");
    resolve(fence + 1, list.length, "attention");
    for (let index = fence + 1; index < list.length; index++) {
      if (list[index].alive) list[index].fenced = true;
      list[index].alive = false;
    }
  }
  resolve(0, list.length, first === "strike" ? "attention" : "strike");
  return { pairs, sequences: list };
}

/** The resolver micromark runs first over the characters `cells` (`FirstKind`): the kind of their
 *  first run, as `pairCells` tokenizes them; undefined where they hold none. */
export function firstKind(cells: readonly string[]): FirstKind | undefined {
  let previous: string | undefined;
  let escaped = false;
  for (let at = 0; at < cells.length; ) {
    const char = cells[at];
    if (char === "\\" && ASCII_PUNCTUATION.test(cells[at + 1] ?? "")) {
      previous = cells[at + 1];
      escaped = true;
      at += 2;
      continue;
    }
    if (char === "*" || char === "_") return "attention";
    if (char === "~") {
      let past = at;
      while (cells[past] === "~") past++;
      const startsNone = previous === "~" && !escaped;
      if (!startsNone && past - at <= 2) return "strike";
      at = startsNone ? at + 1 : past;
    } else {
      at++;
    }
    previous = char;
    escaped = false;
  }
  return undefined;
}

/** What a cell of a window the split checks stands for: a delimiter of a fixed mark or a literal
 *  character (`fixed`), the block of delimiters the key writes, by segment (`block`), a part of the
 *  person's delimiters the window checks against its segment (`part`, by its index among the
 *  window's parts), or a delimiter of the person's that the pass places but has not checked yet
 *  (`held`): by its segment, the segment's width up to its mark (`upto`), whether its mark is an
 *  emphasis, and how many cells of its person's run follow its mark's delimiter (`trail`); or
 *  anything else (`other`). */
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
  if (char === undefined || char === "" || /^\s/u.test(char)) return "space";
  if (char === "*" || char === "_" || char === "~") return "attention";
  return /^[\p{P}\p{S}]/u.test(char) ? "mark" : "word";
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

/** `cells` with a backslash before each delimiter character and backtick. */
export function escapedCells(cells: readonly Cell[]): Cell[] {
  return cells.flatMap((cell) =>
    /^[*_~`]$/.test(cell.char) ? [{ char: "\\", tag: OTHER }, cell] : [cell]
  );
}

/** Whether micromark's pairs `pairs` of the window `cells` are the ones meant: each a fixed mark's
 *  own two delimiters at its width, or a part of the window's checked parts (`parts`, their
 *  lengths) taken by its own segment of the block; every checked part taken whole; every fixed
 *  mark both of whose delimiters stand in the window paired once; and nothing else paired. */
export function meant(
  cells: readonly Cell[],
  pairs: readonly CellPair[],
  marks: ReadonlyMap<number, RunMark>,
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
 *  parts of the lengths `parts`, and the runs micromark reads in it. */
export function windowHolds(
  window: Window,
  first: FirstKind,
  marks: ReadonlyMap<number, RunMark>,
  parts: readonly number[]
) {
  const { pairs, sequences } = pairCells(
    window.cells.map((cell) => cell.char),
    first,
    window.noClose,
    window.fences
  );
  return { ok: meant(window.cells, pairs, marks, parts), sequences };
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

/** Lengths beyond four in the classes micromark's pairing tells apart: 4, 5 and 6 by their rest
 *  modulo 3. A run that long walks through every rest a pairing can block at, and a remainder of
 *  1 or 2 is all that tells a strong's step from an emphasis' (`attention.js:69`, `:74`). */
export function lengthClass(length: number): number {
  return length <= 4 ? length : 4 + ((length - 4) % 3);
}

/** Whether the cell at `at` of `cells` is escaped: an odd run of backslashes stands before it. */
function escapedAt(cells: readonly Cell[], at: number): boolean {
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

/** The code of an opener the words leave alive, as the checks after it read it: its character,
 *  its length's rest modulo 3 (a strikethrough's whole length), and whether it can close. Any pair
 *  with it is wrong, and the rule of three reads no more of its length (`attention.js:69`). */
export function aliveCode(sequence: Sequence): string {
  const rest = sequence.char === "~" ? sequence.len : ((sequence.len - 1) % 3) + 1;
  return `${sequence.char}${rest}${sequence.close ? "c" : ""}`;
}

/** `window` with a run alone for each opener of `codes` (`aliveCode`), none tried as a closer. */
export function withAlive(window: Window, codes: readonly string[]): Window {
  for (const code of codes) {
    window.noClose.add(window.cells.length + 1);
    const run = Array.from({ length: Number(code[1]) }, () => ({ char: code[0], tag: OTHER }));
    window.cells.push(...island(run, true, code.endsWith("c")));
  }
  return window;
}

/** The codes of a pass state's key for `cells`: each cell's character and what it stands for, a
 *  run of cells alike as one code with its length's class (`lengthClass`); `held` gives the code of
 *  a cell the pass placed. */
export function cellsKey(
  cells: readonly Cell[],
  held: (tag: Extract<Tag, { kind: "held" }>) => string
): string {
  const codes: string[] = [];
  let previous = "";
  let count = 0;
  for (const cell of cells) {
    const { tag } = cell;
    const code =
      cell.char +
      (tag.kind === "held"
        ? held(tag)
        : tag.kind === "fixed"
          ? tag.owner === "literal"
            ? "l"
            : `m${tag.owner.mark}${tag.owner.open ? "o" : "c"}`
          : tag.kind === "other"
            ? ""
            : tag.kind);
    if (code === previous) {
      count++;
      continue;
    }
    if (count > 0) codes.push(`${previous}*${lengthClass(count)}`);
    previous = code;
    count = 1;
  }
  if (count > 0) codes.push(`${previous}*${lengthClass(count)}`);
  return codes.join("|");
}

/** The edit that puts a backslash before each delimiter and backtick of `text` from the first of
 *  `offsets` to past the last. */
export function escapeEdit(text: string, offsets: readonly number[]): SourceEdit {
  const start = offsets[0];
  const end = offsets[offsets.length - 1] + 1;
  return { end, start, text: text.slice(start, end).replace(/[*_~`]/g, "\\$&") };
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
 *  groups, in the same order; the cells of the words between them (`gaps`), `gaps[g]` on group
 *  `g`'s outer side and `gaps[g + 1]` on its inner side, the side of the block, so `gaps[0]` holds
 *  the words farthest from the block and the last gap those that touch it; how many literal
 *  delimiters of one character stand in that last gap right beside the block (`edge`); the class
 *  of the character beside the block's outer end (`outer`); the resolver micromark runs first;
 *  whether the escape pass puts a backslash before the side's first character (`openingEscaped`);
 *  and the run table's marks. */
export interface Side {
  readonly right: boolean;
  readonly unknowns: readonly Unknown[];
  readonly groups: readonly Group[];
  readonly gaps: readonly (readonly Cell[])[];
  readonly gapOffsets: readonly (readonly number[])[];
  readonly edge: number;
  readonly outer: Neighbour;
  readonly first: FirstKind;
  readonly openingEscaped: boolean;
  readonly marks: ReadonlyMap<number, RunMark>;
}

/** The cells of a scope that a side's words take: from `from` to `to`, with the characters
 *  `prefix` before them and `suffix` after them, which stand for a link or a code span beside the
 *  block or for a link's brackets. */
export interface Region {
  readonly from: number;
  readonly to: number;
  readonly prefix: readonly string[];
  readonly suffix: readonly string[];
}

/** The side of scope `scope` of `runs` (`Side`) for the unknowns `unknownMarks`, its words the
 *  region `region`, with `outer` the character beside the block's outer end. */
export function sideOf(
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
    ...region.prefix.map((char) => ({ cell: { char, tag: OTHER }, offset: -1 })),
  ];
  for (let at = region.from; at < region.to; at++) {
    const held = cells.owners[at];
    words.push({
      cell: {
        char: cells.chars[at],
        tag: held === undefined ? OTHER : { kind: "fixed", owner: held },
      },
      offset: cells.offsets[at],
    });
  }
  words.push(...region.suffix.map((char) => ({ cell: { char, tag: OTHER }, offset: -1 })));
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
  const wordChars = words.map((entry) => entry.cell.char);
  return {
    edge,
    first:
      firstKind(right ? [...block, ...wordChars] : [...wordChars, ...block.reverse()]) ??
      "attention",
    gapOffsets: gaps.map((each) => each.map((entry) => entry.offset)),
    gaps: gaps.map((each) => each.map((entry) => entry.cell)),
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
    const outside = (mark: Mark) => !stack.some((each) => each.start === mark.start);
    const edgeLeft = innermost ? closed.filter(outside) : [];
    const edgeRight = innermost ? opened.filter(outside) : [];
    const [prefix, suffix] = scope === 0 ? [[], []] : [["["], ["]"]];
    const leftRegion =
      scope === 0 && link !== undefined
        ? span(0, cellAt(cells, link.start), [], linkCells(link))
        : code !== undefined && innermost
          ? span(0, cellAt(cells, code.start), prefix, codeCells)
          : span(0, cellAt(cells, cut.cut - width(edgeLeft)), prefix, []);
    const rightRegion =
      scope === 0 && link !== undefined
        ? span(cellAt(cells, link.end), end, linkCells(link), [])
        : code !== undefined && innermost
          ? span(cellAt(cells, code.end), end, codeCells, suffix)
          : span(cellAt(cells, cut.resume + width(edgeRight)), end, [], suffix);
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
